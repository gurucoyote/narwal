//go:build linux

package narwal

import (
	"fmt"
	"net"
	"os"
	"os/signal"
	"sync/atomic"
	"syscall"
)

// attachClient is the caller's side: raw terminal, the size as the first frame,
// typing out, the box's stream in, and Ctrl-P Ctrl-Q to let go without ending
// the box. The terminal is given back on every way out - a returned terminal
// without echo is the worst kind of leftover.
func attachClient(conn net.Conn, dir string, stdin, stdout, stderr *os.File) int {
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
