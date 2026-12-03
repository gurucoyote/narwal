//go:build linux

package narwal

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

// runExec is "narwal exec", the equivalent of docker exec.
//
// The work has to happen in a process of its own, because a namespace belongs
// to the thread that switches, and Go moves goroutines between threads. So the
// parent writes a small spec and re-execs itself; the child locks its thread,
// joins the box's namespaces and only then starts the command.
type execSpec struct {
	PID  int      `json:"pid"`
	Argv []string `json:"argv"`
	Env  []string `json:"env"`
	Cwd  string   `json:"cwd"`
}

func runExec(args []string, stdin, stdout, stderr *os.File) int {
	interactive := false
	var envs []string
	i := 0
	for ; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "-i" || a == "--interactive":
			interactive = true
		case a == "-e" || a == "--env":
			if i+1 >= len(args) {
				fmt.Fprintln(stderr, "narwal exec: -e needs a value")
				return 2
			}
			i++
			envs = append(envs, args[i])
		case strings.HasPrefix(a, "--env="):
			envs = append(envs, strings.TrimPrefix(a, "--env="))
		case a == "--":
			i++
			goto rest
		case strings.HasPrefix(a, "-") && len(a) > 1:
			fmt.Fprintf(stderr, "narwal exec: unknown flag %q\n", a)
			return 2
		default:
			goto rest
		}
	}
rest:
	_ = interactive
	if i >= len(args) {
		fmt.Fprintln(stderr, "narwal exec: usage: narwal exec [-i] [-e K=V] NAME CMD [ARGS...]")
		return 2
	}
	name := args[i]
	argv := args[i+1:]
	if len(argv) == 0 {
		fmt.Fprintln(stderr, "narwal exec: no command given")
		return 2
	}

	dir := boxDir(name)
	st, err := readBoxState(dir)
	if err != nil {
		fmt.Fprintf(stderr, "narwal exec: no such box %q\n", name)
		return 1
	}
	if _, done := readExitCode(dir); done || !boxAlive(st.PID) {
		fmt.Fprintf(stderr, "narwal exec: %s is not running\n", name)
		return 1
	}

	spec, _ := readSpecOf(dir)
	env := spec.Env
	for _, kv := range envs {
		env = append(env, kv)
	}
	if len(env) == 0 {
		env = []string{"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"}
	}
	cwd := spec.Cwd
	if cwd == "" {
		cwd = "/"
	}

	b, err := json.Marshal(execSpec{PID: st.PID, Argv: argv, Env: env, Cwd: cwd})
	if err != nil {
		fmt.Fprintf(stderr, "narwal exec: %v\n", err)
		return 1
	}
	f, err := os.CreateTemp("", "narwal-exec-*.json")
	if err != nil {
		fmt.Fprintf(stderr, "narwal exec: %v\n", err)
		return 1
	}
	defer os.Remove(f.Name())
	if _, err := f.Write(b); err != nil {
		fmt.Fprintf(stderr, "narwal exec: %v\n", err)
		return 1
	}
	f.Close()

	exe := "/proc/self/exe"
	childArgs := []string{"__exec", f.Name()}
	if real, err := os.Readlink(exe); err != nil || filepath.Base(real) != "narwal" {
		childArgs = append([]string{"narwal"}, childArgs...)
	}
	cmd := exec.Command(exe, childArgs...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdin, stdout, stderr
	if err := cmd.Run(); err != nil {
		return exitCode(err)
	}
	return 0
}

// initExec is the child side: put the command into the box, then run it.
//
// Why this does not simply call setns itself, measured on this kernel:
//
//	setns(2) for a mount namespace fails with EINVAL when the caller shares its
//	filesystem with other threads - and the Go runtime always has more than one
//	thread. A single-threaded caller (python, a C helper) succeeds on the same
//	descriptor, so it is not a permission problem: ipc and uts namespaces do
//	switch fine from Go, mount namespaces do not.
//
// So the switch is handed to util-linux' nsenter when it exists, which is small,
// universal and does exactly this one thing. Without it, the fallback keeps what
// Go can do (uts, ipc) and enters the box's file tree through /proc/<pid>/root
// with chroot - the pid namespace is not joined that way, and the fallback says
// so instead of pretending.
func initExec(args []string, stderr *os.File) int {
	if len(args) != 1 {
		fmt.Fprintln(stderr, "narwal: __exec needs a spec file")
		return 2
	}
	b, err := os.ReadFile(args[0])
	if err != nil {
		fmt.Fprintf(stderr, "narwal: __exec: %v\n", err)
		return 1
	}
	var spec execSpec
	if err := json.Unmarshal(b, &spec); err != nil {
		fmt.Fprintf(stderr, "narwal: __exec: %v\n", err)
		return 1
	}
	if len(spec.Argv) == 0 {
		fmt.Fprintln(stderr, "narwal: __exec: empty command")
		return 2
	}

	if nsenter, err := exec.LookPath("nsenter"); err == nil {
		argv := append([]string{nsenter,
			"-t", strconv.Itoa(spec.PID),
			"-m", "-u", "-i", "-p", "-n", "-w" + spec.Cwd, "--"}, spec.Argv...)
		return syscallExec(argv, spec.Env, stderr)
	}

	// Fallback: the namespaces Go can join, then the box's file tree.
	for _, n := range []struct {
		name string
		flag int
	}{{"uts", unix.CLONE_NEWUTS}, {"ipc", unix.CLONE_NEWIPC}} {
		f, err := os.Open(fmt.Sprintf("/proc/%d/ns/%s", spec.PID, n.name))
		if err != nil {
			fmt.Fprintf(stderr, "narwal exec: %v\n", err)
			return 1
		}
		if err := unix.Setns(int(f.Fd()), n.flag); err != nil {
			f.Close()
			fmt.Fprintf(stderr, "narwal exec: setns(%s): %v\n", n.name, err)
			return 1
		}
		f.Close()
	}
	root := fmt.Sprintf("/proc/%d/root", spec.PID)
	if err := syscall.Chroot(root); err != nil {
		fmt.Fprintf(stderr, "narwal exec: chroot %s: %v (nsenter would join the pid namespace too)\n", root, err)
		return 1
	}
	if err := os.Chdir(spec.Cwd); err != nil {
		os.Chdir("/")
	}
	return syscallExec(spec.Argv, spec.Env, stderr)
}

// syscallExec replaces this process with the command, so stdio and the exit
// code belong to it without any copying.
func syscallExec(argv, env []string, stderr *os.File) int {
	if err := syscall.Exec(argv[0], argv, env); err != nil {
		fmt.Fprintf(stderr, "narwal exec: %v\n", err)
		if errors.Is(err, os.ErrNotExist) {
			return 127
		}
		return 126
	}
	return 0
}
