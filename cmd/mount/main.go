// Command mount is the mount used inside the WSL rootfs this project ships.
// WSL's /init calls /bin/mount for drvfs, so the distribution needs one even
// though narwal itself never mounts anything of its own.
package main

import (
	"os"

	"github.com/gurucoyote/narwal/internal/mount"
)

func main() {
	os.Exit(mount.Run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}
