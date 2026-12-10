//go:build linux

package narwal

import (
	"bufio"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync"
	"time"

	"golang.org/x/sys/unix"
)

// listenConsole creates the socket a detached box's terminal is reached through
// and returns it as a descriptor for the box's init.
//
// The ticket proposed binding inside the box through a directory fd. The host is
// simpler and the result is the same: a unix socket is a file, the namespace does
// not matter, only the path - and the path narwal owns is the box directory,
// which is where "narwal attach" dials. What the init needs is the listening
// socket itself, and it gets it as one of the fds it inherits.
func listenConsole(dir string) (*os.File, error) {
	path := filepath.Join(dir, consoleSock)
	// A restart leaves the old socket in place, and binding on top of an existing
	// socket file fails with EADDRINUSE.
	_ = os.Remove(path)
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return nil, err
	}
	// Nobody else removes the file: the init does it when the box ends, and a
	// stop that kills the init leaves it for "narwal rm" with the directory.
	ln.SetUnlinkOnClose(false)
	f, err := ln.File()
	if err != nil {
		ln.Close()
		return nil, err
	}
	ln.Close()
	return f, nil
}

// consoleListener turns the inherited descriptor into a listener. The name given
// to the file is what errors say, not what is dialled.
func consoleListener(f *os.File) (net.Listener, error) {
	ln, err := net.FileListener(f)
	if err != nil {
		return nil, err
	}
	return ln, nil
}

// sameUser asks the kernel who is on the other end. The socket is 0600 inside the
// box directory, so this is the second lock, not the only one - but a copy of the
// path with other modes (a bind mount, a backup restored with the wrong umask)
// would otherwise hand the box's terminal to a stranger, and the kernel knows the
// answer for free. kern checks the peer the same way; the role model was worth
// following here.
func sameUser(c net.Conn) bool {
	uc, ok := c.(*net.UnixConn)
	if !ok {
		return false
	}
	raw, err := uc.SyscallConn()
	if err != nil {
		return false
	}
	var uid uint32
	var credErr error
	if err := raw.Control(func(fd uintptr) {
		cred, err := unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
		if err != nil {
			credErr = err
			return
		}
		uid = cred.Uid
	}); err != nil || credErr != nil {
		return false
	}
	return int(uid) == os.Getuid()
}

// serveConsoleInput reads the client's frames and applies them: typing goes to
// the terminal's master, a resize goes to the slave's size. A client that speaks
// something else ends its own attachment, nothing more - the box must not die of
// a confused reader.
func serveConsoleInput(master *os.File, c net.Conn) {
	br := bufio.NewReaderSize(c, 32*1024)
	var n [4]byte
	for {
		t, err := br.ReadByte()
		if err != nil {
			return
		}
		switch t {
		case consoleInput:
			if _, err := io.ReadFull(br, n[:2]); err != nil {
				return
			}
			size := int(binary.BigEndian.Uint16(n[:2]))
			if _, err := io.CopyN(master, br, int64(size)); err != nil {
				return
			}
		case consoleResize:
			if _, err := io.ReadFull(br, n[:]); err != nil {
				return
			}
			setWinSize(master, &unix.Winsize{
				Row: binary.BigEndian.Uint16(n[0:2]),
				Col: binary.BigEndian.Uint16(n[2:4]),
			})
		default:
			return
		}
	}
}

// ttyRelayConsole is the relay of a box that was started detached with -t: the
// program's terminal belongs to nobody until someone attaches, so everything it
// writes goes to the log as well - "narwal logs" stays the record, as the ticket
// asked - and a client that is there sees it live. One client at a time; a
// second is told so in a sentence instead of sharing the keystrokes.
//
// done is closed when the program ended. Closing the master ends the reader.
func ttyRelayConsole(master *os.File, logOut io.Writer, ln net.Listener, done <-chan struct{}) {
	var mu sync.Mutex
	clients := map[net.Conn]struct{}{}

	add := func(c net.Conn) {
		mu.Lock()
		clients[c] = struct{}{}
		mu.Unlock()
	}
	drop := func(c net.Conn) {
		mu.Lock()
		_, had := clients[c]
		delete(clients, c)
		mu.Unlock()
		if had {
			c.Close()
		}
	}
	// broadcast writes to everyone who is there; a client that cannot be written
	// to any more is gone, not a reason to stop the box.
	broadcast := func(p []byte) {
		mu.Lock()
		all := make([]net.Conn, 0, len(clients))
		for c := range clients {
			all = append(all, c)
		}
		mu.Unlock()
		for _, c := range all {
			if _, err := c.Write(p); err != nil {
				drop(c)
			}
		}
	}

	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			if !sameUser(c) {
				fmt.Fprint(c, "narwal: this terminal belongs to another user\r\n")
				c.Close()
				continue
			}
			add(c)
			go func(c net.Conn) {
				serveConsoleInput(master, c)
				drop(c)
			}(c)
		}
	}()

	readDone := make(chan struct{})
	go func() {
		defer close(readDone)
		buf := make([]byte, 32*1024)
		for {
			n, err := master.Read(buf)
			if n > 0 {
				if _, werr := logOut.Write(buf[:n]); werr != nil {
					return
				}
				broadcast(buf[:n])
			}
			if err != nil {
				return
			}
		}
	}()

	<-done
	select {
	case <-readDone:
	case <-time.After(200 * time.Millisecond):
	}
	master.Close()
	ln.Close()
	mu.Lock()
	for c := range clients {
		c.Close()
	}
	clients = map[net.Conn]struct{}{}
	mu.Unlock()
}

// consoleInputOnly is the accept loop of a box that has stdin but no terminal:
// what a client types goes into the program's stdin, and the client reads the
// program's output from the log. There is nothing to fan out, so no client
// bookkeeping - the pipe is the shared thing, and the kernel queues it.
func consoleInputOnly(ln net.Listener, stdin *os.File) {
	for {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		if !sameUser(c) {
			fmt.Fprint(c, "narwal: this stdin belongs to another user\r\n")
			c.Close()
			continue
		}
		go func(c net.Conn) {
			serveConsoleInput(stdin, c)
			c.Close()
		}(c)
	}
}
