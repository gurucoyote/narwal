//go:build windows

package narwal

import (
	"fmt"
	"os"
)

// Run on Windows: a box is Linux namespaces - mount, overlayfs, netlink - and
// Windows has none of them. This repository does not port the command and does
// not pretend to. The akmesh binary forwards `akmesh narwal` into its WSL
// distribution (its internal/wslrun); that path names akmesh artefacts and
// therefore stays in akmesh, not here.
func Run(cmd string, args []string, stdin *os.File, stdout, stderr *os.File) int {
	fmt.Fprintf(stderr, "%s: boxes are Linux namespaces; the standalone narwal does not run on Windows\n", cmd)
	fmt.Fprintf(stderr, "%s: use akmesh narwal, which forwards the call into its WSL distribution\n", cmd)
	return 1
}
