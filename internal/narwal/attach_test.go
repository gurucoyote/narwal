//go:build linux

package narwal

import (
	"bytes"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// The pair has to be found across read boundaries, and a Ctrl-P that is not
// followed by Ctrl-Q is typing: ctrl-P is "previous line" in many shells, and a
// terminal that swallows it lies.
func TestDetachScan(t *testing.T) {
	var d detachScan
	out, detach := d.feed([]byte("ab"))
	if string(out) != "ab" || detach {
		t.Fatalf("plain typing: %q detach=%v", out, detach)
	}
	// Ctrl-P alone, then a letter: both bytes are typing.
	out, detach = d.feed([]byte{0x10})
	if len(out) != 0 || detach {
		t.Fatalf("Ctrl-P held: %q detach=%v", out, detach)
	}
	out, detach = d.feed([]byte("x"))
	if string(out) != "\x10x" || detach {
		t.Fatalf("Ctrl-P x: %q detach=%v", out, detach)
	}
	// The pair, split over two reads.
	if out, detach = d.feed([]byte("a\x10")); string(out) != "a" || detach {
		t.Fatalf("half pair: %q detach=%v", out, detach)
	}
	if _, detach = d.feed([]byte{0x11}); !detach {
		t.Fatal("the pair was not seen")
	}
	// Two Ctrl-P in a row: the first is typing, the second may start the pair.
	out, detach = d.feed([]byte{0x10, 0x10})
	if len(out) != 1 || out[0] != 0x10 || detach {
		t.Fatalf("double Ctrl-P: %q detach=%v", out, detach)
	}
}

// The frames carry what the box needs: typing arrives on the terminal, a resize
// arrives as a size, and everything the program writes goes to the log and to the
// one client that is there. This is the relay a detached -t box runs, with a real
// pty and a real socket.
func TestConsoleSocketCarriesTheTerminal(t *testing.T) {
	dir := t.TempDir()
	master, slavePath, err := openPTY()
	if err != nil {
		t.Fatal(err)
	}
	slave, err := os.OpenFile(slavePath, os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer slave.Close()

	f, err := listenConsole(dir)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := consoleListener(f)
	f.Close()
	if err != nil {
		t.Fatal(err)
	}

	var log bytes.Buffer
	done := make(chan struct{})
	relayEnd := make(chan struct{})
	go func() {
		ttyRelayConsole(master, &log, ln, done)
		close(relayEnd)
	}()
	t.Cleanup(func() {
		close(done)
		<-relayEnd
	})

	conn, err := net.Dial("unix", filepath.Join(dir, consoleSock))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	// A resize is a size on the slave afterwards.
	if err := writeConsoleResize(conn, 40, 120); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		if ws := winSize(slave); ws != nil && ws.Row == 40 && ws.Col == 120 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("size did not arrive: %+v", winSize(slave))
		}
		time.Sleep(10 * time.Millisecond)
	}

	// Typing arrives on the slave.
	if err := writeConsoleInput(conn, []byte("echo-hallo\n")); err != nil {
		t.Fatal(err)
	}
	got := make([]byte, len("echo-hallo\n"))
	slave.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := io.ReadFull(slave, got); err != nil {
		t.Fatalf("typing did not arrive: %v", err)
	}
	if string(got) != "echo-hallo\n" {
		t.Fatalf("the slave read %q", got)
	}

	// The terminal echoes what was typed back to whoever is attached; that echo
	// belongs to the terminal, so it is drained before the program's own output
	// is read.
	conn.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
	junk := make([]byte, 256)
	for {
		if _, err := conn.Read(junk); err != nil {
			break
		}
	}

	// What the program writes reaches the log and the client.
	if _, err := slave.Write([]byte("ausgabe\n")); err != nil {
		t.Fatal(err)
	}
	// The line discipline turns the newline into CR LF on the way out, exactly as
	// on a real terminal.
	out := make([]byte, len("ausgabe\r\n"))
	conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := io.ReadFull(conn, out); err != nil {
		t.Fatalf("output did not arrive: %v", err)
	}
	if string(out) != "ausgabe\r\n" {
		t.Fatalf("the client read %q", out)
	}
	if !strings.Contains(log.String(), "ausgabe") {
		t.Fatalf("the log is missing the output: %q", log.String())
	}

	// A second attachment is allowed, as in docker and in kern: it sees the same
	// output and its typing lands on the same terminal.
	second, err := net.Dial("unix", filepath.Join(dir, consoleSock))
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	// Dial returns when the connection is queued, not when the box accepted it, so
	// the box writes again until the new client is on the list.
	both := make([]byte, len("fuer-beide\r\n"))
	heard := false
	for i := 0; i < 40 && !heard; i++ {
		if _, err := slave.Write([]byte("fuer-beide\n")); err != nil {
			t.Fatal(err)
		}
		second.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
		if _, err := io.ReadFull(second, both); err == nil {
			heard = true
			break
		}
	}
	if !heard {
		t.Fatal("the second client heard nothing")
	}
	if first := make([]byte, len(both)); true {
		conn.SetReadDeadline(time.Now().Add(2 * time.Second))
		if _, err := io.ReadFull(conn, first); err != nil {
			t.Fatalf("the first client stopped hearing: %v", err)
		}
		if string(first) != string(both) {
			t.Fatalf("the two clients read different things: %q vs %q", first, both)
		}
	}
}

// The terminal belongs to the box, not to the attachment: closing the client ends
// the attachment only, so a later one finds the same box and the same log.
func TestConsoleSurvivesAClient(t *testing.T) {
	dir := t.TempDir()
	master, slavePath, err := openPTY()
	if err != nil {
		t.Fatal(err)
	}
	slave, err := os.OpenFile(slavePath, os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer slave.Close()

	f, err := listenConsole(dir)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := consoleListener(f)
	f.Close()
	if err != nil {
		t.Fatal(err)
	}
	var log bytes.Buffer
	done := make(chan struct{})
	relayEnd := make(chan struct{})
	go func() {
		ttyRelayConsole(master, &log, ln, done)
		close(relayEnd)
	}()
	t.Cleanup(func() {
		close(done)
		<-relayEnd
	})

	first, err := net.Dial("unix", filepath.Join(dir, consoleSock))
	if err != nil {
		t.Fatal(err)
	}
	first.Close()
	time.Sleep(100 * time.Millisecond)

	// The box keeps writing with nobody attached: the log is the record.
	if _, err := slave.Write([]byte("ohne-anhaenger\n")); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for !strings.Contains(log.String(), "ohne-anhaenger") {
		if time.Now().After(deadline) {
			t.Fatalf("the log stayed behind: %q", log.String())
		}
		time.Sleep(10 * time.Millisecond)
	}

	second, err := net.Dial("unix", filepath.Join(dir, consoleSock))
	if err != nil {
		t.Fatalf("a second attachment was refused: %v", err)
	}
	defer second.Close()
	// Dial returns when the connection is queued, not when the box accepted it, so
	// the box writes until the new client is on the list.
	out := make([]byte, len("mit-anhaenger\r\n"))
	heard := false
	for i := 0; i < 40 && !heard; i++ {
		if _, err := slave.Write([]byte("mit-anhaenger\n")); err != nil {
			t.Fatal(err)
		}
		second.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
		if _, err := io.ReadFull(second, out); err == nil {
			heard = true
			break
		}
	}
	if !heard {
		t.Fatal("the second client heard nothing")
	}
}

// the listener has to be reachable at the path the client dials, and the file it
// leaves behind must not keep a restart from binding again.
func TestListenConsoleRebinds(t *testing.T) {
	dir := t.TempDir()
	f, err := listenConsole(dir)
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	if _, err := os.Stat(filepath.Join(dir, consoleSock)); err != nil {
		t.Fatalf("no socket at the box path: %v", err)
	}
	again, err := listenConsole(dir)
	if err != nil {
		t.Fatalf("a restart could not bind: %v", err)
	}
	again.Close()
}

// A box without a terminal keeps a pipe for stdin: what a client sends has to
// arrive there, byte for byte, and a client that speaks nonsense must not take the
// pipe with it.
func TestConsoleInputFeedsStdin(t *testing.T) {
	dir := t.TempDir()
	f, err := listenConsole(dir)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := consoleListener(f)
	f.Close()
	if err != nil {
		t.Fatal(err)
	}
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	go consoleInputOnly(ln, w)
	t.Cleanup(func() { ln.Close(); w.Close() })

	conn, err := net.Dial("unix", filepath.Join(dir, consoleSock))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := writeConsoleInput(conn, []byte("hallo-box\n")); err != nil {
		t.Fatal(err)
	}
	got := make([]byte, len("hallo-box\n"))
	r.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := io.ReadFull(r, got); err != nil {
		t.Fatalf("the stdin pipe heard nothing: %v", err)
	}
	if string(got) != "hallo-box\n" {
		t.Fatalf("the pipe read %q", got)
	}

	// A resize frame makes no sense without a terminal and must not end the box.
	if err := writeConsoleResize(conn, 30, 100); err != nil {
		t.Fatal(err)
	}
	if err := writeConsoleInput(conn, []byte("weiter\n")); err != nil {
		t.Fatal(err)
	}
	next := make([]byte, len("weiter\n"))
	r.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := io.ReadFull(r, next); err != nil {
		t.Fatalf("the pipe stopped after a resize: %v", err)
	}
}
