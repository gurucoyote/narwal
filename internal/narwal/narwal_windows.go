//go:build windows

package narwal

import (
	"fmt"
	"os"

	"github.com/gurucoyote/narwal/internal/wslrun"
)

// Forward is the embedder's route into a Linux distribution, for an embedder
// that wants to name its own distribution and its own program path. Windows has
// no boxes - they are mount, overlayfs, netlink and namespaces - so this module
// keeps the Linux side in a WSL distribution and hands the call over: through
// Forward when an embedder set one, through its own wslrun route otherwise.
var Forward func(cmd string, args []string, stdin *os.File, stdout, stderr *os.File) int

// Run answers the WSL commands here, because they are about a distribution and
// not in one, and hands every other command to the route.
func Run(cmd string, args []string, stdin *os.File, stdout, stderr *os.File) int {
	if len(args) > 0 {
		if code, ok := runWSL(args[0], args[1:], stdin, stdout, stderr); ok {
			return code
		}
	}
	if Forward != nil {
		return Forward(cmd, args, stdin, stdout, stderr)
	}
	if len(args) == 0 {
		fmt.Fprint(stdout, wslUsage)
		return 0
	}
	return wslrun.Run(cmd, args, stdin, stdout, stderr)
}

// SetForward installs the embedder's route. Called once, from the embedder's
// main, before any command runs.
func SetForward(forward func(cmd string, args []string, stdin *os.File, stdout, stderr *os.File) int) {
	Forward = forward
}
