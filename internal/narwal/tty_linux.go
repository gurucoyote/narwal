//go:build linux

package narwal

// A terminal for the program in the box. The pair is opened INSIDE the box,
// after the pivot, and the box's init relays it to the pipes the host gave it.
//
// Why inside: /dev/pts in a box is its own devpts instance, so a pty opened on
// the host is a node that does not exist in the box's view - the program sees a
// terminal on its stdio but ttyname(3) fails with "not a tty" and /dev/pts/<n>
// is missing (measured 10.12.2026). Opening it in the box fixes both without
// handing the box a share of the host's ptys.
//
// Why the relay and not the master itself: an fd from the box's devpts would
// have to travel out over SCM_RIGHTS; a relay to the pipes is the same work and
// is exactly what "attach" will need later, where the far end is a socket.
//
// The system calls follow suntoad's cmd/st/pty_linux.go (open, size, raw mode,
// session leader); the relay is narwal's own.

import (
	"encoding/binary"
	"errors"
	"io"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// openPTY opens a terminal pair. The master comes back as a file, the slave as
// its path: the caller opens the slave itself and hands it to the program, so
// the program's 0/1/2 are the terminal and not a pipe.
func openPTY() (*os.File, string, error) {
	fd, err := unix.Open("/dev/ptmx", unix.O_RDWR|unix.O_NOCTTY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, "", err
	}
	if err := unix.IoctlSetPointerInt(fd, unix.TIOCSPTLCK, 0); err != nil {
		unix.Close(fd)
		return nil, "", err
	}
	n, err := unix.IoctlGetInt(fd, unix.TIOCGPTN)
	if err != nil {
		unix.Close(fd)
		return nil, "", err
	}
	return os.NewFile(uintptr(fd), "ptmx"), "/dev/pts/" + strconv.Itoa(n), nil
}

// isTerminal asks the terminal itself. This, not "the /dev/tty node exists", is
// the honest question: wsl.exe hands a box a working /dev/tty even when the
// standard fds are pipes (measured 09.12.2026), so a check on the node would
// promise a terminal that is not there.
func isTerminal(f *os.File) bool {
	if f == nil {
		return false
	}
	_, err := unix.IoctlGetTermios(int(f.Fd()), unix.TCGETS)
	return err == nil
}

// winSize reads the size of a terminal; nil when it has none or says 0x0.
func winSize(f *os.File) *unix.Winsize {
	if f == nil {
		return nil
	}
	ws, err := unix.IoctlGetWinsize(int(f.Fd()), unix.TIOCGWINSZ)
	if err != nil || ws.Col == 0 || ws.Row == 0 {
		return nil
	}
	return ws
}

// setWinSize tells a terminal how big it is. On the master this is also the
// resize signal: the kernel sends SIGWINCH to the box's foreground program.
func setWinSize(f *os.File, ws *unix.Winsize) {
	if f == nil || ws == nil {
		return
	}
	_ = unix.IoctlSetWinsize(int(f.Fd()), unix.TIOCSWINSZ, ws)
}

// makeRaw puts the caller's terminal into raw mode and returns the way back.
// Without it every key would be echoed twice, and Ctrl-C would reach narwal
// instead of the line discipline in the box.
func makeRaw(f *os.File) (func(), error) {
	fd := int(f.Fd())
	old, err := unix.IoctlGetTermios(fd, unix.TCGETS)
	if err != nil {
		return nil, err
	}
	raw := *old
	raw.Iflag &^= unix.IGNBRK | unix.BRKINT | unix.PARMRK | unix.ISTRIP |
		unix.INLCR | unix.IGNCR | unix.ICRNL | unix.IXON
	raw.Oflag &^= unix.OPOST
	raw.Lflag &^= unix.ECHO | unix.ECHONL | unix.ICANON | unix.ISIG | unix.IEXTEN
	raw.Cflag &^= unix.CSIZE | unix.PARENB
	raw.Cflag |= unix.CS8
	raw.Cc[unix.VMIN] = 1
	raw.Cc[unix.VTIME] = 0
	if err := unix.IoctlSetTermios(fd, unix.TCSETS, &raw); err != nil {
		return nil, err
	}
	return func() { _ = unix.IoctlSetTermios(fd, unix.TCSETS, old) }, nil
}

// ttyAttr makes the program a session leader and gives it the terminal as its
// controlling terminal - the part that turns the /dev/tty node from ENXIO into
// a working device. Ctty counts in the child's own file table, so 0 means "the
// child's stdin is the terminal".
func ttyAttr(ctty int) *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: ctty}
}

// errNoTTY is the refusal a caller gets when it asks for a terminal without
// having one: docker's sentence, because that is what tools look for.
var errNoTTY = errors.New("the input device is not a TTY")

// ttyControl is the host's half: the caller's terminal in raw mode, and the
// window size sent down the control pipe whenever it changes.
type ttyControl struct {
	stdin   *os.File
	ctrl    *os.File
	restore func()
	winch   chan os.Signal
	off     chan struct{}
}

// startTTYControl puts the caller's terminal into raw mode and prepares to
// report its size. The returned pipe is the box's side: it must reach the init
// as an extra file.
func startTTYControl(stdin *os.File) (*ttyControl, *os.File, error) {
	ctrlR, ctrlW, err := os.Pipe()
	if err != nil {
		return nil, nil, err
	}
	restore, err := makeRaw(stdin)
	if err != nil {
		ctrlR.Close()
		ctrlW.Close()
		return nil, nil, err
	}
	c := &ttyControl{stdin: stdin, ctrl: ctrlW, restore: restore,
		winch: make(chan os.Signal, 1), off: make(chan struct{})}
	rows, cols := c.size()
	c.send(rows, cols)
	signal.Notify(c.winch, syscall.SIGWINCH)
	go func() {
		for {
			select {
			case <-c.winch:
				rows, cols := c.size()
				c.send(rows, cols)
			case <-c.off:
				return
			}
		}
	}()
	return c, ctrlR, nil
}

// size is the caller's window as the box will hear it.
func (c *ttyControl) size() (rows, cols uint16) {
	ws := winSize(c.stdin)
	if ws == nil {
		return 24, 80
	}
	return ws.Row, ws.Col
}

// startTTYControlFixed is the API's half: there is no terminal on this side, so
// nothing to make raw and nothing to follow - only the size the client named in
// ConsoleSize, and the client's own SIGWINCH is its business.
func startTTYControlFixed(rows, cols uint16) (*ttyControl, *os.File, error) {
	ctrlR, ctrlW, err := os.Pipe()
	if err != nil {
		return nil, nil, err
	}
	c := &ttyControl{ctrl: ctrlW}
	c.send(rows, cols)
	return c, ctrlR, nil
}

// send writes one size frame: rows and columns, four bytes, big endian. A
// broken pipe means the box is gone, which the exit path handles anyway.
func (c *ttyControl) send(rows, cols uint16) {
	var b [4]byte
	binary.BigEndian.PutUint16(b[0:2], rows)
	binary.BigEndian.PutUint16(b[2:4], cols)
	_, _ = c.ctrl.Write(b[:])
}

// stop gives the caller's terminal back. Without this a failed run leaves the
// shell without echo, which is the worst kind of leftover.
func (c *ttyControl) stop() {
	if c == nil {
		return
	}
	if c.winch != nil {
		signal.Stop(c.winch)
	}
	if c.off != nil {
		close(c.off)
	}
	c.ctrl.Close()
	if c.restore != nil {
		c.restore()
		c.restore = nil
	}
}

// ttyRelay runs in the box's init: it copies the program's terminal to the
// pipes the host gave it and back, and applies the resizes that arrive on the
// control pipe. done is closed when the program ended, so the relay can take
// what is still in the buffer before the init exits.
func ttyRelay(master, in, out *os.File, ctrl *os.File, done <-chan struct{}) {
	readDone := make(chan struct{})
	go func() {
		defer close(readDone)
		_, _ = io.Copy(out, master)
	}()
	go func() { _, _ = io.Copy(master, in) }()
	go func() {
		var b [4]byte
		for {
			if _, err := io.ReadFull(ctrl, b[:]); err != nil {
				return
			}
			setWinSize(master, &unix.Winsize{
				Row: binary.BigEndian.Uint16(b[0:2]),
				Col: binary.BigEndian.Uint16(b[2:4]),
			})
		}
	}()
	<-done
	select {
	case <-readDone:
	case <-time.After(200 * time.Millisecond):
	}
	master.Close()
}

// makeCbreak takes the line discipline out of the way without taking the echo
// with it: a typed byte arrives at once, the terminal still shows what was
// typed, and ^Q is not eaten by flow control. That is what an attachment to a box
// without a terminal needs - the box has no pty to echo, so the caller's terminal
// has to ("cooked" would delay every byte until Enter and swallow the detach pair;
// full raw would make the caller type blind).
func makeCbreak(f *os.File) (func(), error) {
	fd := int(f.Fd())
	old, err := unix.IoctlGetTermios(fd, unix.TCGETS)
	if err != nil {
		return nil, err
	}
	cbreak := *old
	cbreak.Lflag &^= unix.ICANON
	cbreak.Iflag &^= unix.IXON
	cbreak.Cc[unix.VMIN] = 1
	cbreak.Cc[unix.VTIME] = 0
	if err := unix.IoctlSetTermios(fd, unix.TCSETS, &cbreak); err != nil {
		return nil, err
	}
	return func() { _ = unix.IoctlSetTermios(fd, unix.TCSETS, old) }, nil
}
