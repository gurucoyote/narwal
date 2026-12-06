// Package narwal is the public entry point of the container command.
//
// The command lives in internal/narwal, because nothing outside this
// repository has a reason to look into its parts. What an embedder needs is one
// function with the signature akmesh's dispatcher uses, and that is Run here -
// the same shape kuhl has at its repository root.
//
// A caller that wants the policy to hold passes the policy before calling Run;
// this package does not know about one.
package narwal

import (
	"os"

	internal "github.com/gurucoyote/narwal/internal/narwal"
)

// Run executes one narwal command line and returns the exit code. cmd is the
// name the call came in under ("narwal"), because error messages and the help
// text use it.
func Run(cmd string, args []string, stdin *os.File, stdout, stderr *os.File) int {
	return internal.Run(cmd, args, stdin, stdout, stderr)
}

// SetForward is the embedder's Windows route: Windows has no boxes, so an
// embedder that can hand the call to a Linux distribution installs that route
// here once, from its main. On Linux it does nothing.
func SetForward(forward func(cmd string, args []string, stdin *os.File, stdout, stderr *os.File) int) {
	internal.SetForward(forward)
}

// SetDistroTar hands the WSL rootfs to wsl-init: the bytes a build embeds, so
// the command needs no file next to the binary. Without it, wsl-init asks for
// --tar.
func SetDistroTar(rootfs []byte) {
	internal.SetDistroTar(rootfs)
}
