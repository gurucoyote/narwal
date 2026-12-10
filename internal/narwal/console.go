package narwal

import (
	"encoding/binary"
	"io"
)

// The console protocol, client to box, one frame at a time: a type byte, then
// either a 16-bit length and that many bytes of typing (consoleInput) or four
// bytes of window size, rows then columns (consoleResize). Frames only in this
// direction; the box sends the raw terminal stream, the same bytes docker's tty
// hands over. One shape on the way in, because a resize has to find its place
// between keystrokes and a bare byte stream has nowhere to put it.
const (
	consoleInput  byte = 0
	consoleResize byte = 1
)

// consoleSock is the name of the socket in the box directory. It is a file, so
// the client dials the path on the host and the init accepts on a descriptor it
// inherited - the network namespace in between does not matter for a unix
// socket, only the file does.
const consoleSock = "console.sock"

// writeConsoleInput sends typing, split into frames the box can read without a
// length beyond 16 bits.
func writeConsoleInput(w io.Writer, p []byte) error {
	for len(p) > 0 {
		n := len(p)
		if n > 0xFFFF {
			n = 0xFFFF
		}
		buf := make([]byte, 3+n)
		buf[0] = consoleInput
		binary.BigEndian.PutUint16(buf[1:3], uint16(n))
		copy(buf[3:], p[:n])
		if _, err := w.Write(buf); err != nil {
			return err
		}
		p = p[n:]
	}
	return nil
}

// writeConsoleResize sends the window size: rows and columns, big endian, the
// same four bytes the -t control pipe uses.
func writeConsoleResize(w io.Writer, rows, cols uint16) error {
	var b [5]byte
	b[0] = consoleResize
	binary.BigEndian.PutUint16(b[1:3], rows)
	binary.BigEndian.PutUint16(b[3:5], cols)
	_, err := w.Write(b[:])
	return err
}

// detachScan looks for docker's detach pair Ctrl-P Ctrl-Q in the typing. The
// pair has to be found across read boundaries, and a Ctrl-P that is not followed
// by Ctrl-Q is ordinary input and has to arrive (Ctrl-P is "previous line" in
// many shells; swallowing it would make the terminal lie).
type detachScan struct {
	held bool // a Ctrl-P is waiting to see whether Ctrl-Q follows
}

// feed returns the bytes to send and whether the pair was seen. The pair itself
// is never sent: it is the way out of the terminal, not typing.
func (d *detachScan) feed(p []byte) (out []byte, detach bool) {
	out = make([]byte, 0, len(p)+1)
	for _, b := range p {
		if d.held {
			d.held = false
			if b == 0x11 {
				return out, true
			}
			out = append(out, 0x10)
		}
		if b == 0x10 {
			d.held = true
			continue
		}
		out = append(out, b)
	}
	return out, false
}
