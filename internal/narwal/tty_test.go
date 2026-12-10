//go:build linux

package narwal

import (
	"bytes"
	"encoding/binary"
	"io"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// runOnTTY starts a shell on a fresh terminal pair and returns what it wrote.
// This is the whole point of -t in one test, with no box and no root: the
// program must see a terminal on its stdio and be able to use /dev/tty.
func runOnTTY(t *testing.T, line string) string {
	t.Helper()
	out, _ := runOnTTYPath(t, line)
	return out
}

// runOnTTYPath is runOnTTY and also hands back which slave the program got.
func runOnTTYPath(t *testing.T, line string) (string, string) {
	t.Helper()
	master, slavePath, err := openPTY()
	if err != nil {
		t.Fatalf("openPTY: %v", err)
	}
	slave, err := os.OpenFile(slavePath, os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		master.Close()
		t.Fatalf("open %s: %v", slavePath, err)
	}
	c := exec.Command("/bin/sh", "-c", line)
	c.Stdin, c.Stdout, c.Stderr = slave, slave, slave
	c.SysProcAttr = ttyAttr(0)
	if err := c.Start(); err != nil {
		slave.Close()
		master.Close()
		t.Fatalf("start: %v", err)
	}
	slave.Close()
	var buf bytes.Buffer
	done := make(chan struct{})
	go func() {
		defer close(done)
		buf.ReadFrom(master)
	}()
	if err := c.Wait(); err != nil {
		master.Close()
		<-done
		t.Fatalf("wait: %v", err)
	}
	master.Close()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("the master did not report the end")
	}
	return buf.String(), slavePath
}

func TestPTYGivesTheProgramATerminal(t *testing.T) {
	out := runOnTTY(t, "test -t 0 && echo stdin-tty; test -t 1 && echo stdout-tty; "+
		"test -t 2 && echo stderr-tty; echo hi > /dev/tty 2>/dev/null && echo ctty-ok")
	for _, want := range []string{"stdin-tty", "stdout-tty", "stderr-tty", "ctty-ok"} {
		if !strings.Contains(out, want) {
			t.Fatalf("%q missing in %q", want, out)
		}
	}
}

func TestPTYIsTheTerminalTheProgramSees(t *testing.T) {
	// The positive test above says a terminal is there; this one says it is ours
	// and not some leftover from the test runner: the tty of the process, its fd 0
	// and /dev/tty all have to be the slave we handed in.
	//
	// The parts are separated by a marker instead of a line ending. A pty turns
	// "\n" into "\r\n" only while OPOST is on, and in CI it was off: the first
	// v0.5.0 run glued two paths into "/dev/pts/0/dev/pts/0" and the test failed
	// over a line ending, not over the terminal (measured 10.12.2026).
	out, slavePath := runOnTTYPath(t, "tty; echo =; readlink /proc/self/fd/0; echo =; readlink /proc/self/fd/2")
	parts := strings.Split(out, "=")
	seen := 0
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		seen++
		if part != slavePath {
			t.Fatalf("the program's terminal is %q, want the slave %q (all output %q)", part, slavePath, out)
		}
	}
	if seen != 3 {
		t.Fatalf("%d answers arrived, want three (%q)", seen, out)
	}
}

func TestWinSizeGoesThroughThePair(t *testing.T) {
	master, slavePath, err := openPTY()
	if err != nil {
		t.Fatalf("openPTY: %v", err)
	}
	defer master.Close()
	slave, err := os.OpenFile(slavePath, os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Fatalf("slave: %v", err)
	}
	defer slave.Close()
	setWinSize(master, &unix.Winsize{Row: 40, Col: 132})
	ws, err := unix.IoctlGetWinsize(int(slave.Fd()), unix.TIOCGWINSZ)
	if err != nil {
		t.Fatalf("TIOCGWINSZ: %v", err)
	}
	if ws.Row != 40 || ws.Col != 132 {
		t.Fatalf("size is %dx%d, want 40x132", ws.Row, ws.Col)
	}
	if got := winSize(slave); got == nil || got.Col != 132 {
		t.Fatalf("winSize read %v", got)
	}
}

func TestMakeRawTakesTheEchoAndGivesItBack(t *testing.T) {
	master, slavePath, err := openPTY()
	if err != nil {
		t.Fatalf("openPTY: %v", err)
	}
	defer master.Close()
	slave, err := os.OpenFile(slavePath, os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Fatalf("slave: %v", err)
	}
	defer slave.Close()
	before, err := unix.IoctlGetTermios(int(slave.Fd()), unix.TCGETS)
	if err != nil {
		t.Fatalf("TCGETS: %v", err)
	}
	restore, err := makeRaw(slave)
	if err != nil {
		t.Fatalf("makeRaw: %v", err)
	}
	raw, err := unix.IoctlGetTermios(int(slave.Fd()), unix.TCGETS)
	if err != nil {
		t.Fatalf("TCGETS: %v", err)
	}
	if raw.Lflag&(unix.ECHO|unix.ICANON|unix.ISIG) != 0 {
		t.Fatalf("raw mode kept ECHO/ICANON/ISIG: %#x", raw.Lflag)
	}
	if raw.Oflag&unix.OPOST != 0 {
		t.Fatalf("raw mode kept OPOST: %#x", raw.Oflag)
	}
	restore()
	back, err := unix.IoctlGetTermios(int(slave.Fd()), unix.TCGETS)
	if err != nil {
		t.Fatalf("TCGETS: %v", err)
	}
	if back.Lflag != before.Lflag || back.Oflag != before.Oflag || back.Iflag != before.Iflag {
		t.Fatalf("terminal not restored: %#x/%#x/%#x, want %#x/%#x/%#x",
			back.Iflag, back.Oflag, back.Lflag, before.Iflag, before.Oflag, before.Lflag)
	}
}

func TestIsTerminalSaysNoForAPipe(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe: %v", err)
	}
	defer r.Close()
	defer w.Close()
	if isTerminal(r) {
		t.Fatal("a pipe is not a terminal")
	}
	if isTerminal(nil) {
		t.Fatal("nil is not a terminal")
	}
}

func TestTTYRelayCarriesInputOutputAndSize(t *testing.T) {
	// The relay is the box-side half of -t: the program's terminal on one side,
	// the host's pipes on the other, resizes on a third. This test wires the
	// same three ends without a box.
	master, slavePath, err := openPTY()
	if err != nil {
		t.Fatalf("openPTY: %v", err)
	}
	slave, err := os.OpenFile(slavePath, os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		master.Close()
		t.Fatalf("slave: %v", err)
	}
	c := exec.Command("/bin/sh", "-c", "sleep 0.2; stty size; read x; echo got=$x")
	c.Stdin, c.Stdout, c.Stderr = slave, slave, slave
	c.SysProcAttr = ttyAttr(0)
	inR, inW, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe: %v", err)
	}
	defer inW.Close()
	outR, outW, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe: %v", err)
	}
	defer outR.Close()
	ctrlR, ctrlW, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe: %v", err)
	}
	defer ctrlW.Close()
	if err := c.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	slave.Close()
	done := make(chan struct{})
	relayEnd := make(chan struct{})
	go func() {
		ttyRelay(master, inR, outW, ctrlR, done)
		close(relayEnd)
	}()
	var frame [4]byte
	binary.BigEndian.PutUint16(frame[0:2], 33)
	binary.BigEndian.PutUint16(frame[2:4], 111)
	if _, err := ctrlW.Write(frame[:]); err != nil {
		t.Fatalf("control: %v", err)
	}
	if _, err := inW.Write([]byte("huhu\n")); err != nil {
		t.Fatalf("input: %v", err)
	}
	if err := c.Wait(); err != nil {
		t.Fatalf("wait: %v", err)
	}
	close(done)
	select {
	case <-relayEnd:
	case <-time.After(2 * time.Second):
		t.Fatal("relay did not end")
	}
	outW.Close()
	got, _ := io.ReadAll(outR)
	text := strings.ReplaceAll(string(got), "\r\n", "\n")
	for _, want := range []string{"33 111", "got=huhu"} {
		if !strings.Contains(text, want) {
			t.Fatalf("%q missing in %q", want, text)
		}
	}
}
