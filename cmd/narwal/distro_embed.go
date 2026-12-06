//go:build windows && narwal_distro

package main

import (
	_ "embed"

	"github.com/gurucoyote/narwal/internal/wslcmd"
)

// The rootfs this binary carries: /bin/narwal plus the few files WSL needs, no
// shell and no busybox. Built by scripts/make-narwal-distro.sh --embed.
//
//go:embed distro/narwal-wsl.tgz
var distroTar []byte

func init() { wslcmd.SetEmbeddedTar(distroTar) }
