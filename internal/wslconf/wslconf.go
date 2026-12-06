// Package wslconf writes /etc/wsl.conf inside a distribution. It is a command of
// its own because WSL reads the file from the running distribution: akmesh.exe
// on Windows cannot write it, so `akmesh wsl install` calls `akmesh wslconf`
// there as root.
package wslconf

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Options are the switches of `akmesh wsl install` that end up in wsl.conf.
type Options struct {
	User      string
	Hostname  string
	Systemd   bool
	NoInterop bool
	NoAuto    bool
}

// DefaultPath is where WSL looks for the file.
const DefaultPath = "/etc/wsl.conf"

// Text builds the file: only the sections that were asked for, so the file says
// what is true and nothing else.
func Text(o Options) string {
	var b strings.Builder
	b.WriteString("# Written by akmesh wslconf; WSL reads this at distribution start.\n")
	if o.User != "" || o.Hostname != "" {
		b.WriteString("[user]\n")
		if o.User != "" {
			fmt.Fprintf(&b, "default=%s\n", o.User)
		}
	}
	if o.Hostname != "" {
		b.WriteString("[network]\n")
		fmt.Fprintf(&b, "hostname=%s\n", o.Hostname)
	}
	if o.NoAuto {
		b.WriteString("[automount]\nenabled=false\n")
	}
	if o.NoInterop {
		b.WriteString("[interop]\nenabled=false\n")
	}
	if o.Systemd {
		b.WriteString("[boot]\nsystemd=true\n")
	}
	return b.String()
}

// Write puts the file in place. A path ending in a directory is not what WSL
// expects, and a failure has to be loud: silently written nothing would look
// like a working distribution with the wrong settings.
func Write(path string, o Options) error {
	if path == "" {
		path = DefaultPath
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(Text(o)), 0o644)
}
