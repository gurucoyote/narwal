//go:build !linux

// Package narwal is Linux only: boxes are Linux namespaces, and pretending
// otherwise on another platform would be a lie in a help text.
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
