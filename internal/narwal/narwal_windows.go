//go:build windows

package narwal

import (
	"os"

	"github.com/gurucoyote/akmesh/internal/wslrun"
)

// Run hands the call to /bin/akmesh in the WSL distribution. Boxes are Linux
// namespaces - mount, overlayfs, netlink, nsenter - and Windows has none of them,
// so the command is not ported but forwarded (acmesh-4uu2). The decision tree
// lives in internal/wslrun, where it can be tested without a Windows host.
func Run(cmd string, args []string, stdin *os.File, stdout, stderr *os.File) int {
	return wslrun.Run(cmd, args, stdin, stdout, stderr)
}
