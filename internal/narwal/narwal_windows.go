//go:build windows

package narwal

import (
	"fmt"
	"os"
)

// Forward is the embedder's route into a Linux distribution. Windows has no
// boxes - they are mount, overlayfs, netlink and namespaces - so this module
// does not implement them. It does not carry that route itself either: the route
// names the embedder's distribution, its /bin/akmesh and its image script, which
// are the embedder's artefacts. akmesh sets this to its wsl.exe route; without
// it, the call is refused honestly instead of being ported.
var Forward func(cmd string, args []string, stdin *os.File, stdout, stderr *os.File) int

// Run either hands the call to the embedder's route or says that there is none.
func Run(cmd string, args []string, stdin *os.File, stdout, stderr *os.File) int {
	if Forward != nil {
		return Forward(cmd, args, stdin, stdout, stderr)
	}
	fmt.Fprintf(stderr, "%s: boxes are Linux namespaces; this Windows build has no route into a distribution\n", cmd)
	fmt.Fprintf(stderr, "%s: an embedder sets narwal.Forward for that; akmesh sets it to its WSL route\n", cmd)
	return 1
}

// SetForward installs the embedder's route. Called once, from the embedder's
// main, before any command runs.
func SetForward(forward func(cmd string, args []string, stdin *os.File, stdout, stderr *os.File) int) {
	Forward = forward
}
