// Package wslcmd carries the commands that manage the WSL distribution narwal is
// handed through to, plus wsl-mount for the drives WSL leaves out:
// wsl-init, wsl-list, wsl-default, wsl-delete, wslconf and wsl-mount.
//
// They are separate commands and not one "wsl" with sub-commands, because the
// binary is a flat list of names everywhere else: one name, one help text, one
// entry in the command list. A caller that knows "narwal wsl-init" needs no
// second lookup to find out what else the group takes.
package wslcmd

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/gurucoyote/narwal/internal/wsl"
	"github.com/gurucoyote/narwal/internal/wslconf"
)

// errHelp is returned by the option parser for --help.
type helpRequest struct{}

func (helpRequest) Error() string { return "help" }

// options is one flat bag with every switch these commands share; each command
// ignores what it does not use and says so in its help text.
type options struct {
	name      string
	dir       string
	tar       string
	user      string
	hostname  string
	version   int
	yes       bool
	path      string
	rest      []string
	noInterop bool
	noAuto    bool
	systemd   bool
}

// parse reads --long value, --long=value and -h. There are no short forms here:
// these commands are typed once, and a long name is the one an agent can read
// back out of --help.
func parse(args []string, o *options) error {
	o.version = 2
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--help" || a == "-h" {
			return helpRequest{}
		}
		if !strings.HasPrefix(a, "--") {
			o.rest = append(o.rest, a)
			continue
		}
		name, value, hasValue := strings.Cut(a[2:], "=")
		take := func() (string, error) {
			if hasValue {
				return value, nil
			}
			i++
			if i >= len(args) {
				return "", fmt.Errorf("--%s needs a value", name)
			}
			return args[i], nil
		}
		switch name {
		case "name":
			v, err := take()
			if err != nil {
				return err
			}
			o.name = v
		case "dir":
			v, err := take()
			if err != nil {
				return err
			}
			o.dir = v
		case "tar":
			v, err := take()
			if err != nil {
				return err
			}
			o.tar = v
		case "path":
			v, err := take()
			if err != nil {
				return err
			}
			o.path = v
		case "user":
			v, err := take()
			if err != nil {
				return err
			}
			o.user = v
		case "hostname":
			v, err := take()
			if err != nil {
				return err
			}
			o.hostname = v
		case "version":
			v, err := take()
			if err != nil {
				return err
			}
			fmt.Sscanf(v, "%d", &o.version)
		case "yes":
			o.yes = true
		case "no-interop":
			o.noInterop = true
		case "no-automount":
			o.noAuto = true
		case "systemd":
			o.systemd = true
		default:
			return fmt.Errorf("unknown option --%s", name)
		}
	}
	return nil
}

// embeddedTar is the rootfs this program carries, if the program carries one.
// wsl-init writes it out and imports it when no --tar is named.
var embeddedTar []byte

// SetEmbeddedTar is called once by the program's init, before any command runs.
func SetEmbeddedTar(b []byte) { embeddedTar = b }

// Init registers the distribution from a rootfs tar and writes its wsl.conf.
func Init(args []string, stdout, stderr io.Writer) int {
	var o options
	if err := parse(args, &o); err != nil {
		if _, ok := err.(helpRequest); ok {
			fmt.Fprint(stdout, initUsage)
			return 0
		}
		fmt.Fprintf(stderr, "wsl-init: %v\n%s", err, initUsage)
		return 2
	}
	if err := wsl.Available(); err != nil {
		fmt.Fprintf(stderr, "wsl-init: %v\n", err)
		return 1
	}
	if o.name == "" {
		o.name = "narwal"
	}
	if o.version == 1 {
		fmt.Fprintf(stderr, "wsl-init: version 1 has no real kernel; boxes need 2\n")
		return 2
	}
	if o.user == "" {
		o.user = "narwal"
	}
	if ok, err := wsl.Registered(o.name); err != nil {
		fmt.Fprintf(stderr, "wsl-init: %v\n", err)
		return 1
	} else if ok {
		fmt.Fprintf(stderr, "wsl-init: %q is already registered; wsl-delete it first\n", o.name)
		return 1
	}

	tar := o.tar
	if tar == "" && len(embeddedTar) > 0 {
		// wsl.exe reads the tar by name, so the copy has to sit on disk for the
		// length of the import; 3,7 MB, written where Windows puts temp files.
		f, err := os.CreateTemp("", "narwal-wsl-*.tar")
		if err != nil {
			fmt.Fprintf(stderr, "wsl-init: %v\n", err)
			return 1
		}
		if _, err := f.Write(embeddedTar); err != nil {
			f.Close()
			os.Remove(f.Name())
			fmt.Fprintf(stderr, "wsl-init: %v\n", err)
			return 1
		}
		f.Close()
		tar = f.Name()
		defer os.Remove(tar)
	}
	if tar == "" {
		exe, err := os.Executable()
		if err != nil {
			fmt.Fprintf(stderr, "wsl-init: %v\n", err)
			return 1
		}
		tar = filepath.Join(filepath.Dir(exe), "narwal-wsl.tar")
	}
	if _, err := os.Stat(tar); err != nil {
		fmt.Fprintf(stderr, "wsl-init: no rootfs tar: %v\nname one with --tar\n", err)
		return 1
	}

	dir := o.dir
	if dir == "" {
		base := os.Getenv("LOCALAPPDATA")
		if base == "" {
			fmt.Fprintf(stderr, "wsl-init: LOCALAPPDATA is not set; name a directory with --dir\n")
			return 1
		}
		dir = filepath.Join(base, "wsl", o.name)
	}

	// wsl --import does not create the install directory; without it the import
	// fails with ERROR_PATH_NOT_FOUND, which reads like a wrong tar path
	// (measured 04.12.2026).
	if err := os.MkdirAll(dir, 0o755); err != nil {
		fmt.Fprintf(stderr, "wsl-init: cannot create %s: %v\n", dir, err)
		return 1
	}
	fmt.Fprintf(stdout, "wsl-init: importing %q into %s\n", o.name, dir)
	if code := wsl.Import(o.name, dir, tar, o.version, stdout, stderr); code != 0 {
		fmt.Fprintf(stderr, "wsl-init: wsl --import ended with %d\n", code)
		return code
	}

	fmt.Fprintf(stdout, "wsl-init: writing /etc/wsl.conf\n")
	confArgs := []string{"/bin/narwal", "wslconf", "--user", o.user}
	if o.hostname != "" {
		confArgs = append(confArgs, "--hostname", o.hostname)
	}
	if o.noInterop {
		confArgs = append(confArgs, "--no-interop")
	}
	if o.noAuto {
		confArgs = append(confArgs, "--no-automount")
	}
	if o.systemd {
		confArgs = append(confArgs, "--systemd")
	}
	if code := wsl.Run(o.name, "root", confArgs, nil, stdout, stderr); code != 0 {
		fmt.Fprintf(stderr, "wsl-init: narwal wslconf in the distribution ended with %d\n", code)
		return code
	}
	// wsl.conf is read when the distribution starts, and the wslconf command
	// above started it; without the terminate the setting would only apply later.
	if code := wsl.Terminate(o.name, stdout, stderr); code != 0 {
		fmt.Fprintf(stderr, "wsl-init: wsl --terminate ended with %d\n", code)
		return code
	}

	fmt.Fprintf(stdout, `
wsl-init: %s is ready.

Networking is a setting for ALL WSL distributions, not for this one; it lives in
%%UserProfile%%\.wslconfig under [wsl2]. For ports of a box to be reachable from
Windows, that file wants:

[wsl2]
localhostForwarding=true

narwal changes no file there. Windows reaches %s with: wsl -d %s --exec /bin/narwal ps
`, o.name, o.name, o.name)
	return 0
}

// List prints the registered distributions.
func List(args []string, stdout, stderr io.Writer) int {
	var o options
	if err := parse(args, &o); err != nil {
		if _, ok := err.(helpRequest); ok {
			fmt.Fprint(stdout, listUsage)
			return 0
		}
		fmt.Fprintf(stderr, "wsl-list: %v\n%s", err, listUsage)
		return 2
	}
	ds, err := wsl.List()
	if err != nil {
		fmt.Fprintf(stderr, "wsl-list: %v\n", err)
		return 1
	}
	for _, d := range ds {
		mark := " "
		if d.Default {
			mark = "*"
		}
		fmt.Fprintf(stdout, "%s %-24s %-12s %d\n", mark, d.Name, d.State, d.Version)
	}
	return 0
}

// mountUsage explains wsl-mount.
const mountUsage = `usage: narwal wsl-mount [DRIVE ...]

Mount the Windows drives WSL left out. WSL mounts fixed drives when the
distribution starts; a USB stick or an SD card stays out, and so does a drive
that appears later. Without arguments every letter from A: to Z: is tried and
only what was mounted is named. A drive that is not connected - a network share
with no server, a card reader without a card - stays out; nothing to do.
`

// MountDrives mounts the Windows drives WSL did not, so narwal can read them.
// Called by hand, and from the Windows route before a command that names a
// path on such a drive (internal/wslrun).
func MountDrives(args []string, stdout, stderr io.Writer) int {
	var o options
	if err := parse(args, &o); err != nil {
		if _, ok := err.(helpRequest); ok {
			fmt.Fprint(stdout, mountUsage)
			return 0
		}
		fmt.Fprintf(stderr, "wsl-mount: %v\n%s", err, mountUsage)
		return 2
	}
	distro, err := wsl.Resolve(o.name)
	if err != nil {
		fmt.Fprintf(stderr, "wsl-mount: %v\n", err)
		return 1
	}
	letters := o.rest
	if len(letters) == 0 {
		for c := 'a'; c <= 'z'; c++ {
			letters = append(letters, string(c))
		}
	}
	mounted := 0
	for _, l := range letters {
		letter := strings.ToUpper(strings.TrimSuffix(l, ":"))
		if len(letter) != 1 || letter[0] < 'A' || letter[0] > 'Z' {
			fmt.Fprintf(stderr, "wsl-mount: %q is no drive letter\n", l)
			return 2
		}
		point := "/mnt/" + strings.ToLower(letter)
		if code := wsl.Run(distro, "root", []string{"/bin/mount", "-t", "drvfs", letter + ":", point}, nil, io.Discard, io.Discard); code == 0 {
			mounted++
			fmt.Fprintf(stdout, "%s: at %s\n", letter, point)
		}
	}
	if mounted == 0 {
		fmt.Fprintln(stderr, "wsl-mount: no drive could be mounted; one that is not connected stays out")
	}
	return 0
}

// Default sets the distribution a bare "wsl" starts.
func Default(args []string, stdout, stderr io.Writer) int {
	var o options
	if err := parse(args, &o); err != nil {
		if _, ok := err.(helpRequest); ok {
			fmt.Fprint(stdout, defaultUsage)
			return 0
		}
		fmt.Fprintf(stderr, "wsl-default: %v\n%s", err, defaultUsage)
		return 2
	}
	name := o.name
	// A bare name is the usual spelling: "narwal wsl-default narwal".
	if name == "" && len(o.rest) > 0 {
		name = o.rest[0]
	}
	if name == "" {
		fmt.Fprintf(stderr, "wsl-default: which distribution?\n%s", defaultUsage)
		return 2
	}
	if ok, err := wsl.Registered(name); err != nil {
		fmt.Fprintf(stderr, "wsl-default: %v\n", err)
		return 1
	} else if !ok {
		fmt.Fprintf(stderr, "wsl-default: %q is not registered\n", name)
		return 1
	}
	if code := wsl.SetDefault(name, stdout, stderr); code != 0 {
		return code
	}
	fmt.Fprintf(stdout, "wsl-default: %s is the default now\n", name)
	return 0
}

// Delete unregisters the distribution. It asks first, because --unregister
// deletes the VHD with everything in it.
func Delete(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	var o options
	if err := parse(args, &o); err != nil {
		if _, ok := err.(helpRequest); ok {
			fmt.Fprint(stdout, deleteUsage)
			return 0
		}
		fmt.Fprintf(stderr, "wsl-delete: %v\n%s", err, deleteUsage)
		return 2
	}
	if o.name == "" {
		o.name = "narwal"
	}
	ok, err := wsl.Registered(o.name)
	if err != nil {
		fmt.Fprintf(stderr, "wsl-delete: %v\n", err)
		return 1
	}
	if !ok {
		fmt.Fprintf(stderr, "wsl-delete: %q is not registered\n", o.name)
		return 1
	}
	if !o.yes {
		fmt.Fprintf(stdout, "wsl-delete: remove %q and its disk? [y/N] ", o.name)
		answer, err := bufio.NewReader(stdin).ReadString('\n')
		answer = strings.TrimSpace(strings.ToLower(answer))
		if err != nil || (answer != "y" && answer != "j" && answer != "yes" && answer != "ja") {
			fmt.Fprintf(stdout, "wsl-delete: nothing removed\n")
			return 1
		}
	}
	if code := wsl.Unregister(o.name, stdout, stderr); code != 0 {
		return code
	}
	fmt.Fprintf(stdout, "wsl-delete: %s is gone\n", o.name)
	return 0
}

// Conf writes /etc/wsl.conf inside the running distribution. `narwal wsl-init`
// calls it there as root; typed by hand it also works.
func Conf(args []string, stdout, stderr io.Writer) int {
	var o options
	if err := parse(args, &o); err != nil {
		if _, ok := err.(helpRequest); ok {
			fmt.Fprint(stdout, confUsage)
			return 0
		}
		fmt.Fprintf(stderr, "wslconf: %v\n%s", err, confUsage)
		return 2
	}
	path := o.path
	if path == "" {
		path = wslconf.DefaultPath
	}
	err := wslconf.Write(path, wslconf.Options{
		User:      o.user,
		Hostname:  o.hostname,
		Systemd:   o.systemd,
		NoInterop: o.noInterop,
		NoAuto:    o.noAuto,
	})
	if err != nil {
		fmt.Fprintf(stderr, "wslconf: %v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "wslconf: wrote %s\n", path)
	return 0
}

const initUsage = `usage: narwal wsl-init [--name narwal] [--dir DIR] [--tar FILE]
                       [--user narwal] [--hostname NAME] [--version 2]
                       [--no-interop] [--no-automount] [--systemd]
  Registers a WSL distribution from a rootfs tar and writes its /etc/wsl.conf.
  --tar   the rootfs, default narwal-wsl.tar next to the binary
  --dir   where Windows keeps the disk, default %LOCALAPPDATA%\wsl\<name>
  --version  2 only: version 1 has no real kernel, boxes cannot run there
  This creates state on the Windows host (a registry entry and a VHD). Nothing
  else in narwal ever does that.
`

const listUsage = `usage: narwal wsl-list
  Prints the registered distributions: name, state, version. A star marks the
  one a bare "wsl" starts.
`

const defaultUsage = `usage: narwal wsl-default [NAME]
  Makes NAME the distribution a bare "wsl" starts.
`

const deleteUsage = `usage: narwal wsl-delete [--name narwal] [--yes]
  Unregisters the distribution and deletes its disk. Without --yes it asks.
`

const confUsage = `usage: narwal wslconf [--path FILE] [--user NAME] [--hostname NAME]
                       [--no-interop] [--no-automount] [--systemd]
  Writes /etc/wsl.conf inside a running distribution. wsl-init calls this in the
  new distribution; it is not meant to be used from outside.
`
