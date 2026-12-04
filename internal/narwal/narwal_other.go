//go:build !linux && !windows

// Package narwal is Linux only: boxes are Linux namespaces, and pretending
// otherwise on another platform would be a lie in a help text. Windows is the one
// exception, and it does not implement anything either: there the call is handed
// to the WSL distribution (narwal_windows.go).
package narwal

import (
	"fmt"
	"os"
)

// Run answers honestly instead of disappearing from the command list.
func Run(cmd string, args []string, stdin *os.File, stdout, stderr *os.File) int {
	fmt.Fprintln(stderr, "narwal: boxes need Linux namespaces; this build has no narwal")
	return 2
}
