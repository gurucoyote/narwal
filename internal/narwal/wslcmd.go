package narwal

import (
	"os"

	"github.com/gurucoyote/narwal/internal/wslcmd"
)

// wslUsage is what this binary says with no arguments. On Windows the boxes
// live in a distribution, so the only commands that run here are the ones
// managing it; everything else is handed over and answered there.
const wslUsage = `Usage: narwal COMMAND

Boxes are Linux namespaces; on Windows they run inside a WSL distribution.

Commands here, about the distribution:
  wsl-init [--name NAME] [--dir DIR] [--tar FILE] [--user NAME]
           [--hostname NAME] [--version 2]
                       import a rootfs tar as a WSL distribution
  wsl-list            list the distributions wsl.exe knows
  wsl-default [NAME]  make a distribution the default one
  wsl-delete [--name NAME] [--yes]
                       unregister a distribution; its directory stays
  wslconf [--path FILE] [--user NAME] [--hostname NAME] [--systemd]
          [--no-interop] [--no-automount]
                       write /etc/wsl.conf inside a running distribution
  wsl-mount [DRIVE ...] mount the Windows drives WSL left out (a USB stick,
                       an SD card); without arguments A: to Z: are tried

Every other command is handed to the distribution and answered there.
`

// SetDistroTar gives wsl-init the rootfs this program carries, for a build of
// this module that embeds one (the standalone binary and akmesh both do). Called
// once from an init, before any command runs; without it wsl-init asks for --tar.
func SetDistroTar(b []byte) { wslcmd.SetEmbeddedTar(b) }

// runWSL answers the commands that manage the distribution itself. They
// are about a distribution, not inside one, which is why they run where the
// caller is instead of being handed over. The second result says whether the
// name was one of them.
func runWSL(sub string, rest []string, stdin, stdout, stderr *os.File) (int, bool) {
	switch sub {
	case "wsl-init":
		return wslcmd.Init(rest, stdout, stderr), true
	case "wsl-list":
		return wslcmd.List(rest, stdout, stderr), true
	case "wsl-default":
		return wslcmd.Default(rest, stdout, stderr), true
	case "wsl-delete":
		return wslcmd.Delete(rest, stdin, stdout, stderr), true
	case "wslconf":
		return wslcmd.Conf(rest, stdout, stderr), true
	case "wsl-mount":
		return wslcmd.MountDrives(rest, stdout, stderr), true
	}
	return 0, false
}
