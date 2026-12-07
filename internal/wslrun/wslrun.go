// Package wslrun hands a command of this binary to the WSL distribution that
// carries the Linux side: boxes, mount and the namespace tools only exist there,
// and porting them to Windows would be a second implementation of the kernel.
//
// Everything here is platform-neutral Go; the Windows build calls it from
// internal/narwal/narwal_windows.go. Keeping it out of a build-tagged file is what
// makes the whole decision tree testable on the Linux host with a stub wsl.exe.
package wslrun

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/gurucoyote/narwal/internal/wsl"
	"github.com/gurucoyote/narwal/internal/wslcmd"
)

// DistroEnv names the distribution to use, when the caller wants a specific one.
const DistroEnv = "AKMESH_WSL_DISTRO"

// interactive reports whether a question can be asked at all. A harness usually
// runs without a terminal, and a prompt there would hang.
func interactive(stdin *os.File) bool {
	if stdin == nil {
		return false
	}
	if strings.HasPrefix(os.Getenv("AKMESH_NO_PROMPT"), "1") {
		return false
	}
	st, err := stdin.Stat()
	if err != nil {
		return false
	}
	return st.Mode()&os.ModeCharDevice != 0
}

// Run hands `narwal <args>` to /bin/narwal in the distribution and returns the
// exit code the Linux side ended with.
func Run(cmd string, args []string, stdin *os.File, stdout, stderr *os.File) int {
	if code, refused := refuseInteractive(cmd, args, stderr); refused {
		return code
	}
	if err := wsl.Available(); err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", cmd, err)
		fmt.Fprintf(stderr, "%s: boxes are Linux namespaces; without WSL there is nothing to hand the call to\n", cmd)
		return 1
	}
	distro, code := pickDistro(cmd, args, stdin, stdout, stderr)
	if code != 0 {
		return code
	}
	if code := ensureNarwal(cmd, distro, stderr); code != 0 {
		return code
	}
	// The program is /bin/narwal itself, so the first word is the subcommand.
	// cmd only names the caller in messages; it is this binary's own name.
	argv := []string{"/bin/narwal"}
	for _, a := range args {
		argv = append(argv, translate(a, distro))
	}
	return wsl.Run(distro, "root", argv, stdin, stdout, stderr)
}

// refuseInteractive stops -it and its spellings with a sentence instead of a hang.
// wsl.exe only hands a terminal to the Linux side when the caller has a console;
// what narwal does with a pty there is not measured yet (acmesh-4uu2).
//
// Only the commands that allocate a terminal are looked at: in build, -t names
// the tag, and a first version refused "narwal build -t x" with the terminal
// sentence (measured 07.12.2026).
func refuseInteractive(cmd string, args []string, stderr *os.File) (int, bool) {
	if len(args) == 0 || (args[0] != "run" && args[0] != "exec") {
		return 0, false
	}
	for _, a := range args {
		if a == "-it" || a == "-ti" || a == "--interactive" || a == "-t" || a == "--tty" {
			fmt.Fprintf(stderr, "%s: %s needs a terminal, and handing one through wsl.exe is not measured yet\n", cmd, a)
			fmt.Fprintf(stderr, "%s: run the box without %s, or start it inside the distribution: wsl -d %s --exec /bin/narwal\n", cmd, a, distroNameHint())
			return 2, true
		}
	}
	return 0, false
}

func distroNameHint() string {
	if name := os.Getenv(DistroEnv); name != "" {
		return name
	}
	return "narwal"
}

// pickDistro resolves the distribution, and offers to create one when there is
// none. Creating one writes a registry entry and a disk on the Windows host, so it
// happens only after a question - and only if a terminal is there to ask.
func pickDistro(cmd string, args []string, stdin, stdout, stderr *os.File) (string, int) {
	distro, err := wsl.Resolve(os.Getenv(DistroEnv))
	if err == nil {
		return distro, 0
	}
	fmt.Fprintf(stderr, "%s: %v\n", cmd, err)
	if !interactive(stdin) {
		fmt.Fprintf(stderr, "%s: create one with: narwal wsl-init\n", cmd)
		fmt.Fprintf(stderr, "%s: or name an existing one in %s\n", cmd, DistroEnv)
		return "", 1
	}
	fmt.Fprintf(stdout, "%s: create the distribution now? It puts a registry entry and a disk on this machine. [y/N] ", cmd)
	answer, rerr := bufio.NewReader(stdin).ReadString('\n')
	answer = strings.ToLower(strings.TrimSpace(answer))
	if rerr != nil || (answer != "y" && answer != "j" && answer != "yes" && answer != "ja") {
		fmt.Fprintf(stdout, "%s: nothing created; boxes need the distribution\n", cmd)
		return "", 1
	}
	name := os.Getenv(DistroEnv)
	initArgs := []string{}
	if name != "" {
		initArgs = append(initArgs, "--name", name)
	}
	if code := wslcmd.Init(initArgs, stdout, stderr); code != 0 {
		fmt.Fprintf(stderr, "%s: the distribution was not created (exit %d)\n", cmd, code)
		return "", 1
	}
	distro, err = wsl.Resolve(os.Getenv(DistroEnv))
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", cmd, err)
		return "", 1
	}
	return distro, 0
}

// ensureNarwal checks that the distribution carries the Linux side of this binary.
// Without it there is nothing to hand the call to, whatever else is installed.
// The probe runs the binary rather than asking a shell about it: a distribution
// made from this binary has no shell, and "test" would need one.
func ensureNarwal(cmd, distro string, stderr *os.File) int {
	if code := wsl.Run(distro, "root", []string{"/bin/narwal", "version"}, nil, io.Discard, io.Discard); code != 0 {
		fmt.Fprintf(stderr, "%s: %s has no /bin/narwal; it is not the narwal distribution\n", cmd, distro)
		fmt.Fprintf(stderr, "%s: create one with narwal wsl-init, or rebuild the image with scripts/make-wsl-image.sh\n", cmd)
		return 1
	}
	return 0
}

// translate turns a Windows path into the one the distribution sees, because a
// bind mount of C:\x from inside Linux would otherwise point at nothing:
// C:\x becomes /mnt/c/x, and the WSL share of a distribution becomes its root.
func translate(spec, distro string) string {
	switch {
	case len(spec) >= 2 && spec[1] == ':' && isDriveLetter(spec[0]):
		path := strings.ReplaceAll(spec[2:], `\`, "/")
		return "/mnt/" + strings.ToLower(string(spec[0])) + path
	case strings.HasPrefix(spec, `\\wsl.localhost\`) || strings.HasPrefix(spec, `\\wsl$\`) || strings.HasPrefix(spec, `//wsl.localhost/`) || strings.HasPrefix(spec, `//wsl$/`):
		return fromShare(spec, distro)
	}
	return spec
}

func isDriveLetter(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

// fromShare maps \\wsl.localhost\<distro>\<rest> to /<rest>. A share of another
// distribution cannot be mapped: this call runs inside ours.
func fromShare(spec, distro string) string {
	rest := spec
	for _, prefix := range []string{`\\wsl.localhost\`, `\\wsl$\`, `//wsl.localhost/`, `//wsl$/`} {
		if after, ok := strings.CutPrefix(rest, prefix); ok {
			rest = after
			break
		}
	}
	name, rest, found := strings.Cut(rest, `\`)
	if !found {
		name, rest, found = strings.Cut(rest, "/")
	}
	if !found || !strings.EqualFold(name, distro) {
		return spec
	}
	return "/" + strings.ReplaceAll(strings.TrimPrefix(rest, "/"), `\`, "/")
}
