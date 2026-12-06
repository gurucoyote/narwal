//go:build !windows

package narwal

import (
	"os"
)

// SetForward exists so an embedder can wire its Windows route without a build
// tag of its own (akmesh calls it from a _windows.go file, and the call would
// not compile here otherwise). Off Windows the command runs itself, so there is
// nothing to hand anything to and this is a no-op.
func SetForward(forward func(cmd string, args []string, stdin *os.File, stdout, stderr *os.File) int) {
}
