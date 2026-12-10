//go:build !linux

package narwal

import (
	"fmt"
	"net"
	"os"
)

// runAttach has no version here either: the Windows dispatcher hands every
// command to /bin/narwal inside the distribution, and there the Linux binary
// does the work. What is left is a sentence instead of a mystery.
func runAttach(args []string, stdin, stdout, stderr *os.File) int {
	fmt.Fprintln(stderr, "narwal attach: no attach on this build; inside the distribution the Linux narwal does it")
	return 1
}

// attachClient has no version here: on Windows the command never reaches this
// package - the dispatcher hands every command to /bin/narwal inside the
// distribution (internal/wslrun), and there it runs the Linux binary. The
// function exists so the package builds, and it says what is missing instead of
// failing in some way.
func attachClient(conn net.Conn, dir string, tty bool, stdin, stdout, stderr *os.File) int {
	fmt.Fprintln(stderr, "narwal attach: no attach on this build; inside the distribution the Linux narwal does it")
	return 1
}
