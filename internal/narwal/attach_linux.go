//go:build linux

package narwal

import (
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// attachClient is the caller's side. A box with a terminal gets the full
// treatment - raw terminal, size, the live stream. A box that only kept its stdin
// open gets what docker and kern give it: typing in, and the output read from the
// log, which is where the program writes anyway (kern follows the log from its end
// for the same reason). The terminal is given back on every way out.
func attachClient(conn net.Conn, dir string, tty bool, stdin, stdout, stderr *os.File) int {
	if !tty {
		return attachStdinClient(conn, dir, stdin, stdout, stderr)
	}
	if !isTerminal(stdin) {
		fmt.Fprintf(stderr, "narwal attach: %v\n", errNoTTY)
		return 1
	}
	restore, err := makeRaw(stdin)
	if err != nil {
		fmt.Fprintf(stderr, "narwal attach: %v\n", err)
		return 1
	}
	defer restore()

	rows, cols := uint16(24), uint16(80)
	if ws := winSize(stdin); ws != nil {
		rows, cols = ws.Row, ws.Col
	}
	if err := writeConsoleResize(conn, rows, cols); err != nil {
		fmt.Fprintf(stderr, "narwal attach: %v\n", err)
		return 1
	}

	// A resize is one frame, not a poll: the terminal tells us, we pass it on.
	// Only changes travel; a signal storm must not become a storm of frames.
	winch := make(chan os.Signal, 1)
	signal.Notify(winch, syscall.SIGWINCH)
	defer signal.Stop(winch)
	go func() {
		for range winch {
			if ws := winSize(stdin); ws != nil && (ws.Row != rows || ws.Col != cols) {
				rows, cols = ws.Row, ws.Col
				if writeConsoleResize(conn, rows, cols) != nil {
					return
				}
			}
		}
	}()

	boxDone := make(chan struct{})
	go func() {
		defer close(boxDone)
		buf := make([]byte, 32*1024)
		for {
			n, err := conn.Read(buf)
			if n > 0 {
				stdout.Write(buf[:n])
			}
			if err != nil {
				return
			}
		}
	}()

	var detached atomic.Bool
	typed := make(chan struct{})
	go func() {
		defer close(typed)
		var scan detachScan
		buf := make([]byte, 4096)
		for {
			n, err := stdin.Read(buf)
			if n > 0 {
				out, detach := scan.feed(buf[:n])
				if len(out) > 0 {
					if werr := writeConsoleInput(conn, out); werr != nil {
						return
					}
				}
				if detach {
					// Docker's own words for the way out, and docker's code for
					// it: moby/term answers the detach pair with EscapeError
					// ("read escape sequence"), and the CLI ends there with 1
					// (kern measured it on Docker 29.1.3: the same message, the
					// same exit code). The box is untouched.
					fmt.Fprint(stderr, "\r\nread escape sequence\n")
					detached.Store(true)
					return
				}
			}
			if err != nil {
				return
			}
		}
	}()

	select {
	case <-boxDone:
		// The box ended while we were on it, so its code is the answer.
	case <-typed:
	}

	// Ctrl-P Ctrl-Q leaves a running box; that is not a failure of the box, but
	// docker's attach ends with 1 there, and matching the tool beats inventing 0.
	// The box's own code, written by the init as it leaves, is the other case.
	if detached.Load() {
		return 1
	}
	if code, ok := readExitCode(dir); ok {
		return code
	}
	return 0
}

// attachStdinClient is the attachment to a box without a terminal: the caller
// types into the box's stdin and reads the box's output from its log, from the end
// of what was already there. No raw mode - there is no terminal state to protect,
// and a pipe on stdin is as good as a keyboard here (kern does the same).
func attachStdinClient(conn net.Conn, dir string, stdin, stdout, stderr *os.File) int {
	// The box has no pty, so this terminal is the one that echoes; cbreak keeps
	// that echo and still lets every byte through at once.
	if isTerminal(stdin) {
		if restore, err := makeCbreak(stdin); err == nil {
			defer restore()
		}
	}
	var detached atomic.Bool
	stop := make(chan struct{})
	var once sync.Once
	go func() {
		var scan detachScan
		buf := make([]byte, 4096)
		for {
			n, err := stdin.Read(buf)
			if n > 0 {
				out, detach := scan.feed(buf[:n])
				if len(out) > 0 {
					if werr := writeConsoleInput(conn, out); werr != nil {
						return
					}
				}
				if detach {
					fmt.Fprint(stderr, "\r\nread escape sequence\n")
					detached.Store(true)
					once.Do(func() { close(stop) })
					return
				}
			}
			if err != nil {
				return
			}
		}
	}()

	code := followLog(dir, stdout, stop)
	if detached.Load() {
		return 1
	}
	return code
}

// followLog prints what the box writes from the moment it is called. The log is
// the box's output, always: an attachment to a box without a terminal reads it
// there instead of keeping a second reader of the program's stdout (kern follows
// the log for exactly this). It ends with the box's exit code, or as soon as stop
// is closed - a detach.
func followLog(dir string, stdout *os.File, stop <-chan struct{}) int {
	f, err := os.Open(filepath.Join(dir, "log"))
	if err != nil {
		fmt.Fprintf(os.Stderr, "narwal attach: %v\n", err)
		return 1
	}
	defer f.Close()
	if _, err := f.Seek(0, io.SeekEnd); err != nil {
		fmt.Fprintf(os.Stderr, "narwal attach: %v\n", err)
		return 1
	}
	buf := make([]byte, 32*1024)
	for {
		select {
		case <-stop:
			return 0
		default:
		}
		n, _ := f.Read(buf)
		if n > 0 {
			stdout.Write(buf[:n])
			continue
		}
		if code, done := readExitCode(dir); done {
			// The exit code is written as the init leaves; give the log's last
			// write a moment, so nothing printed at the very end is lost.
			time.Sleep(100 * time.Millisecond)
			for {
				n, _ := f.Read(buf)
				if n == 0 {
					break
				}
				stdout.Write(buf[:n])
			}
			return code
		}
		time.Sleep(100 * time.Millisecond)
	}
}
