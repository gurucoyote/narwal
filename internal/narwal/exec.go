//go:build linux

package narwal

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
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
	// The ids the box runs as: a command inside a box must not be root just
	// because the caller on the host is.
	UID    uint32   `json:"uid,omitempty"`
	GID    uint32   `json:"gid,omitempty"`
	Groups []uint32 `json:"groups,omitempty"`
	// KeepID says the box maps the requested id onto the caller, so the program
	// lives one user namespace deeper than the box's init. The command then runs
	// in a fresh namespace of its own, with the id mapped onto 0 - the same
	// keepIDAttr the start uses, because nsenter cannot setuid to an id the
	// outer mapping does not hold (measured 08.12.2026).
	KeepID bool `json:"keep_id,omitempty"`
	// Inside says the namespaces are already entered: narwal was re-executed by
	// nsenter from inside the box and has nothing left to join.
	Inside bool `json:"inside,omitempty"`
	// Seccomp is the box's setting: "" means the deny list, "off" means none.
	Seccomp string `json:"seccomp,omitempty"`
	// Tty asks for a terminal. The pair is opened by the helper inside the box,
	// which then relays it to the stdio the CLI handed down (narwal-bay).
	Tty bool `json:"tty,omitempty"`
}

// execTTY is the terminal an exec asks for: whether, and the size the client
// named. The CLI fills the size from the caller's own terminal; the API takes it
// from the start body, where a tool sends ConsoleSize.
type execTTY struct {
	On   bool
	Rows uint16
	Cols uint16
}

func runExec(args []string, stdin, stdout, stderr *os.File) int {
	interactive := false
	tty := false
	var envs []string
	userFlag := ""
	i := 0
	for ; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "-i" || a == "--interactive":
			interactive = true
		case a == "-t" || a == "--tty" || a == "-it" || a == "-ti":
			tty = true
		case a == "-e" || a == "--env":
			if i+1 >= len(args) {
				fmt.Fprintln(stderr, "narwal exec: -e needs a value")
				return 2
			}
			i++
			envs = append(envs, args[i])
		case strings.HasPrefix(a, "--env="):
			envs = append(envs, strings.TrimPrefix(a, "--env="))
		case a == "-u" || a == "--user":
			if i+1 >= len(args) {
				fmt.Fprintln(stderr, "narwal exec: -u needs a value")
				return 2
			}
			i++
			userFlag = args[i]
		case strings.HasPrefix(a, "--user="):
			userFlag = strings.TrimPrefix(a, "--user=")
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
		fmt.Fprintln(stderr, "narwal exec: usage: narwal exec [-i] [-t] [-e K=V] NAME CMD [ARGS...]")
		return 2
	}
	name := args[i]
	argv := args[i+1:]
	if len(argv) == 0 {
		fmt.Fprintln(stderr, "narwal exec: no command given")
		return 2
	}
	if tty && !isTerminal(stdin) {
		fmt.Fprintf(stderr, "narwal exec: -t needs a terminal on stdin: %v\n", errNoTTY)
		return 1
	}

	code, err := execInBox(name, argv, envs, userFlag, "", stdin, stdout, stderr, execTTY{On: tty})
	if err != nil {
		fmt.Fprintf(stderr, "narwal exec: %v\n", err)
	}
	return code
}

// execInBox runs argv inside a running box and answers its exit code. The
// streams are io.Reader and io.Writer, not files, so the API can hand it a
// socket instead of a terminal; the command line and the API share this one
// implementation.
func execInBox(name string, argv, envs []string, userFlag, workdir string, stdin io.Reader, stdout, stderr io.Writer, tty execTTY) (int, error) {
	dir := boxDir(name)
	st, err := readBoxState(dir)
	if err != nil {
		return 1, fmt.Errorf("no such box %q", name)
	}
	if _, done := readExitCode(dir); done || !boxAlive(st.PID) {
		return 1, fmt.Errorf("%s is not running", name)
	}

	spec, _ := readSpecOf(dir)
	env := spec.Env
	env = append(env, envs...)
	if len(env) == 0 {
		env = []string{"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"}
	}
	cwd := workdir
	if cwd == "" {
		cwd = spec.Cwd
	}
	if cwd == "" {
		cwd = "/"
	}

	// The box runs as its own user; exec takes the same ids unless -u says
	// otherwise, and -u is resolved against the image like run does it.
	ids := userIDs{UID: spec.UID, GID: spec.GID, Groups: spec.Groups}
	if userFlag != "" {
		ids, err = resolveUser(spec.Rootfs, userFlag)
		if err != nil {
			return 125, err
		}
	}

	// Root inside a keep-id box is the box's own root: the outer namespace maps
	// id 0 onto the caller, so no nesting is needed and `exec -u root` is the
	// way to install a package. Any other id cannot be added later - the
	// namespace maps exactly one.
	keepID := spec.Userns == "keep-id" && os.Geteuid() != 0
	if keepID && (ids.UID != spec.UID || ids.GID != spec.GID) {
		if ids.isRoot() {
			keepID = false
		} else {
			return 2, fmt.Errorf("a keep-id box maps one id (%d:%d), so -u cannot change it", spec.UID, spec.GID)
		}
	}

	b, err := json.Marshal(execSpec{PID: st.PID, Argv: argv, Env: env, Cwd: cwd,
		UID: ids.UID, GID: ids.GID, Groups: ids.Groups,
		KeepID: keepID, Seccomp: spec.Seccomp, Tty: tty.On})
	if err != nil {
		return 1, err
	}
	f, err := os.CreateTemp("", "narwal-exec-*.json")
	if err != nil {
		return 1, err
	}
	defer os.Remove(f.Name())
	if _, err := f.Write(b); err != nil {
		return 1, err
	}
	f.Close()

	exe := "/proc/self/exe"
	childArgs := selfArgs("__exec", f.Name())
	cmd := exec.Command(exe, childArgs...)
	cmd.Env = initEnv()
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdin, stdout, stderr
	if tty.On {
		// The box's helper owns the pty itself; the resize channel reaches it as
		// fd 3 (narwal-bay). A caller with a terminal gets raw mode and follows
		// its size; a client through the API has none and sends ConsoleSize.
		var ctrlR *os.File
		var terr error
		if f, ok := stdin.(*os.File); ok && isTerminal(f) {
			tc, r, err := startTTYControl(f)
			terr = err
			if err == nil {
				defer tc.stop()
			}
			ctrlR = r
		} else {
			rows, cols := tty.Rows, tty.Cols
			if rows == 0 {
				rows = 24
			}
			if cols == 0 {
				cols = 80
			}
			tc, r, err := startTTYControlFixed(rows, cols)
			terr = err
			if err == nil {
				defer tc.stop()
			}
			ctrlR = r
		}
		if terr != nil {
			return 1, fmt.Errorf("no terminal: %w", terr)
		}
		defer ctrlR.Close()
		cmd.ExtraFiles = append(cmd.ExtraFiles, ctrlR)
	}
	if err := cmd.Run(); err != nil {
		return exitCode(err), nil
	}
	return 0, nil
}

// initExec is the child side: put the command into the box, then run it.
//
// Why this does not simply call setns and exec (measured 06.12.2026,
// acmesh-yiqv):
//
//   - setns(2) for a mount namespace fails with EINVAL while the caller shares
//     its fs_struct with another thread, and the Go runtime always has more
//     than one. unshare(CLONE_FS) gives this thread its own fs_struct and the
//     join then succeeds; measured on kernel 6.18 with a Go probe.
//   - setns(CLONE_NEWPID) applies to children only: a process that replaces
//     itself with the command stays in the host pid namespace. So the command
//     is started as a child and waited for, and the child lands in the box.
//   - the descriptors have to be opened before the first join, because after
//     joining the mount namespace /proc belongs to the box and the host pid is
//     no longer in it.
//
// nsenter stays the first choice: it forwards signals and is the well-known
// tool. The fallback joins all four namespaces (mount, uts, ipc, pid) itself.
func initExec(args []string, stderr *os.File) int {
	if len(args) != 1 {
		fmt.Fprintln(stderr, "narwal: __exec needs a spec file")
		return 2
	}
	var b []byte
	var err error
	if args[0] == "-" {
		// Handed over on a descriptor: inside the box the host's temp directory
		// is not the box's, so a path would not resolve.
		b, err = io.ReadAll(os.NewFile(specFd, "narwal-spec"))
	} else {
		b, err = os.ReadFile(args[0])
	}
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

	// Inside: nsenter has entered the box on our behalf, so there is nothing to
	// join - only the program is left, and with keep-id it needs one user
	// namespace more than the box's init.
	if spec.Inside {
		return runChild(spec, lookInBox(spec.Argv[0], envValue(spec.Env, "PATH")), stderr)
	}

	// A root box would inherit the caller's supplementary groups through
	// nsenter and the fallback alike (measured 07.12.2026: disk was readable
	// inside). Clearing them here works for both paths, because this process is
	// the one that execs or forks. An unprivileged caller keeps its own groups:
	// setgroups needs a capability it does not have.
	if spec.UID == 0 && spec.GID == 0 && os.Geteuid() == 0 {
		if err := unixSetgroups(nil); err != nil {
			fmt.Fprintf(stderr, "narwal exec: setgroups: %v\n", err)
			return 1
		}
	}

	// nsenter cannot enter a user namespace on behalf of a named user, so a box
	// that runs as a named user takes the fallback path: only there can the ids
	// be applied before the program starts. For a root box it can, and must:
	// without -U the command runs in the host's user namespace as real root and
	// reads what the box itself cannot (measured 07.12.2026: a 0640 file
	// 1001:disk was readable through exec while run was denied).
	rootBox := spec.UID == 0 && spec.GID == 0
	if nsenter, err := exec.LookPath("nsenter"); err == nil && (rootBox || spec.KeepID) {
		joins := nsenterJoins(os.Geteuid())
		// BusyBox nsenter chdir's BEFORE it joins the namespaces, so a plain
		// -w/tmp lands on the HOST's /tmp - "." then points outside the box
		// (measured 07.12.2026: the inode was the host's, the marker in the
		// host directory was invisible to the box's own /tmp). Going through
		// /proc/<pid>/root resolves the box's directory in the host's
		// namespace; after the joins "." is that very directory.
		cwd := spec.Cwd
		if cwd == "" {
			cwd = "/"
		}
		boxCwd := boxCwdOf(spec.PID, cwd)
		run := spec.Argv
		if spec.Tty || (spec.KeepID && !rootBox) {
			// nsenter replaces this process, so it cannot relay a terminal
			// afterwards. With -t the command therefore runs under narwal
			// itself inside the box, which opens the pty and relays it; the
			// keep-id case already needed that helper for its extra user
			// namespace.
			if err := passSelfAndSpec(spec); err != nil {
				fmt.Fprintf(stderr, "narwal exec: %v\n", err)
				return 1
			}
			run = append([]string{"/proc/self/fd/" + strconv.Itoa(selfFd)}, selfArgs("__exec", "-")...)
		}
		argv := append([]string{nsenter, "-t", strconv.Itoa(spec.PID)},
			append(joins, "-w"+boxCwd, "--")...)
		argv = append(argv, run...)
		return syscallExec(argv, spec.Env, stderr)
	}
	return fallbackExec(spec, stderr)
}

// selfFd carries this binary into the box, specFd the exec spec: inside the box
// neither the host path of the executable nor the host's temp directory
// resolves (measured 08.12.2026: /proc/self/exe inside the box is busybox's
// applet lookup, the binary through an inherited descriptor is narwal).
const (
	selfFd = 9
	specFd = 8
)

// passSelfAndSpec hands both to the process nsenter starts. os/exec and os.Open
// mark their descriptors close-on-exec, so the flags are cleared by hand.
func passSelfAndSpec(spec execSpec) error {
	self, err := os.Open("/proc/self/exe")
	if err != nil {
		return err
	}
	if err := handToChild(self, selfFd); err != nil {
		self.Close()
		return fmt.Errorf("hand the binary to the box: %v", err)
	}
	if int(self.Fd()) != selfFd {
		self.Close()
	}
	spec.Inside = true
	b, err := json.Marshal(spec)
	if err != nil {
		return err
	}
	r, w, err := os.Pipe()
	if err != nil {
		return err
	}
	if _, err := w.Write(b); err != nil {
		w.Close()
		r.Close()
		return err
	}
	w.Close()
	if err := handToChild(r, specFd); err != nil {
		r.Close()
		return fmt.Errorf("hand the spec to the box: %v", err)
	}
	if int(r.Fd()) != specFd {
		r.Close()
	}
	return nil
}

// handToChild puts f on the fixed number the helper inside the box expects and
// clears close-on-exec. A descriptor that already sits on that number stays
// there: dup3 answers EINVAL when both arguments are the same, and the number is
// only a convention - with -t the pipe landed on 8 by itself (measured
// 10.12.2026). The caller keeps it open; closing it here would take the number
// away again.
func handToChild(f *os.File, fd int) error {
	if int(f.Fd()) != fd {
		if err := unix.Dup2(int(f.Fd()), fd); err != nil {
			return err
		}
	}
	if _, err := unix.FcntlInt(uintptr(fd), unix.F_SETFD, 0); err != nil {
		return err
	}
	return nil
}

// nsenterJoins is the flag list for entering a box. Root may join the user
// namespace outright. An unprivileged caller may join the one its own euid owns
// - that is how the box was created - and is root inside it, which is what makes
// the mount, ipc and pid namespaces behind it reachable at all (measured
// 07.12.2026; before that, exec as a normal user died on 'ipc: Operation not
// permitted'). --preserve-credentials keeps nsenter from calling setgroups,
// which such a namespace forbids.
func nsenterJoins(euid int) []string {
	joins := []string{"-m", "-u", "-i", "-p", "-n"}
	if euid == 0 {
		return append([]string{"-U"}, joins...)
	}
	return append([]string{"-U", "--preserve-credentials"}, joins...)
}

// boxCwdOf is the box's working directory as seen from the HOST: BusyBox
// nsenter chdir's before it joins the namespaces, so a plain path would land in
// the host's tree and "." would point outside the box.
func boxCwdOf(pid int, cwd string) string {
	if cwd == "" {
		cwd = "/"
	}
	return "/proc/" + strconv.Itoa(pid) + "/root" + cwd
}

// fallbackExec joins the box's namespaces without nsenter and runs the command
// as a child, so that the pid namespace applies to it.
func fallbackExec(spec execSpec, stderr *os.File) int {
	// The joined namespaces belong to the THREAD that switched: setns installs a
	// new nsproxy for the calling task, and a fork from another thread would
	// copy the old one - the child then runs on the host (measured 06.12.2026:
	// the command saw the host root while no call had failed). Locking the
	// goroutine to its thread keeps the fork on the joined thread.
	runtime.LockOSThread()
	joins := []struct {
		name string
		flag int
	}{
		{"mnt", unix.CLONE_NEWNS},
		{"uts", unix.CLONE_NEWUTS},
		{"ipc", unix.CLONE_NEWIPC},
		{"net", unix.CLONE_NEWNET},
		{"pid", unix.CLONE_NEWPID},
	}
	fds := make([]*os.File, 0, len(joins))
	defer func() {
		for _, f := range fds {
			f.Close()
		}
	}()
	for _, j := range joins {
		f, err := os.Open(fmt.Sprintf("/proc/%d/ns/%s", spec.PID, j.name))
		if err != nil {
			fmt.Fprintf(stderr, "narwal exec: %v\n", err)
			return 1
		}
		fds = append(fds, f)
	}
	if err := unix.Unshare(unix.CLONE_FS); err != nil {
		fmt.Fprintf(stderr, "narwal exec: unshare(CLONE_FS): %v\n", err)
		return 1
	}
	for i, j := range joins {
		if err := unix.Setns(int(fds[i].Fd()), j.flag); err != nil {
			fmt.Fprintf(stderr, "narwal exec: setns(%s): %v\n", j.name, err)
			return 1
		}
	}

	// The command has to be found in the box's PATH, not the host's, and
	// exec.LookPath was measured to fail here even though /bin/true exists in
	// the joined tree - so the lookup is done by hand against the box's PATH.
	// nsenter does the same by exec'ing inside the box.
	prog := lookInBox(spec.Argv[0], envValue(spec.Env, "PATH"))
	return runChild(spec, prog, stderr)
}

// runChild starts the command as a child and waits for it. A child, because
// setns(CLONE_NEWPID) applies to children only. With keep-id the child also gets
// a user namespace of its own, in which the id it was told to run as is 0 - the
// same keepIDAttr the start uses, and the reason `narwal exec` can hand a
// keep-id box a user it can name (measured 08.12.2026).
func runChild(spec execSpec, prog string, stderr *os.File) int {
	cwd := spec.Cwd
	if cwd == "" {
		cwd = "/"
	}
	// The same deny list the box's init installed, for a command that never
	// went through it.
	if spec.Seccomp != "off" {
		if err := installSeccomp(); err != nil {
			fmt.Fprintf(stderr, "narwal exec: %v\n", err)
			return 1
		}
	}
	// -t: the terminal is opened here, inside the box, and relayed to the stdio
	// the CLI handed down - the same shape the box's init uses for run, and for
	// the same reason: a pty from outside the box is a node the box cannot see
	// (docs/design/pty.md). fd 3 is the resize channel.
	var ttyMaster, ttySlave *os.File
	if spec.Tty {
		master, slavePath, err := openPTY()
		if err != nil {
			fmt.Fprintf(stderr, "narwal exec: no terminal: %v\n", err)
			return 1
		}
		slave, err := os.OpenFile(slavePath, os.O_RDWR|syscall.O_NOCTTY, 0)
		if err != nil {
			master.Close()
			fmt.Fprintf(stderr, "narwal exec: %v\n", err)
			return 1
		}
		ttyMaster, ttySlave = master, slave
	}
	cmd := exec.Command(prog, spec.Argv[1:]...)
	cmd.Dir = cwd
	cmd.Env = spec.Env
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if ttySlave != nil {
		// One stream, as docker's -t makes it.
		cmd.Stdin, cmd.Stdout, cmd.Stderr = ttySlave, ttySlave, ttySlave
	}
	switch {
	case spec.KeepID && !(spec.UID == 0 && spec.GID == 0):
		cmd.SysProcAttr = keepIDAttr(userIDs{UID: spec.UID, GID: spec.GID})
	case spec.UID != 0 || spec.GID != 0:
		// The child drops the ids itself; doing it with setuid here would also
		// take the capability to wait for it, and the forward of signals.
		cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{
			Uid: spec.UID, Gid: spec.GID, Groups: spec.Groups,
		}}
	}
	if ttySlave != nil {
		// The program becomes a session leader that owns the terminal; without
		// it /dev/tty stays ENXIO and Ctrl-C has no foreground group to hit.
		if cmd.SysProcAttr == nil {
			cmd.SysProcAttr = &syscall.SysProcAttr{}
		}
		cmd.SysProcAttr.Setsid, cmd.SysProcAttr.Setctty, cmd.SysProcAttr.Ctty = true, true, 0
	}

	// nsenter forwards signals; the child has to get them too, or Ctrl-C in an
	// interactive exec only kills the helper.
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, unix.SIGINT, unix.SIGTERM, unix.SIGHUP, unix.SIGQUIT, unix.SIGWINCH)
	defer signal.Stop(sigs)
	go func() {
		for s := range sigs {
			if p := cmd.Process; p != nil {
				p.Signal(s)
			}
		}
	}()

	var err error
	if ttySlave != nil {
		if serr := cmd.Start(); serr != nil {
			fmt.Fprintf(stderr, "narwal exec: %v\n", serr)
			return 1
		}
		ttySlave.Close()
		stop := make(chan struct{})
		relayEnd := make(chan struct{})
		go func() {
			ttyRelay(ttyMaster, os.Stdin, os.Stdout, os.NewFile(3, "tty-control"), stop)
			close(relayEnd)
		}()
		err = cmd.Wait()
		// Drain what the program still wrote before this helper goes away.
		close(stop)
		<-relayEnd
	} else {
		err = cmd.Run()
	}
	if cmd.ProcessState == nil {
		fmt.Fprintf(stderr, "narwal exec: %v\n", err)
		if errors.Is(err, os.ErrNotExist) {
			return 127
		}
		return 1
	}
	return exitStatus(cmd.ProcessState)
}

// lookInBox resolves a command name against the box's PATH. An error is not
// fatal here: if nothing is found the name is handed to exec unchanged, which
// reports the honest "not found" for the box.
func lookInBox(name, path string) string {
	if strings.ContainsRune(name, '/') {
		return name
	}
	if path == "" {
		path = "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"
	}
	for _, dir := range strings.Split(path, ":") {
		if dir == "" {
			continue
		}
		cand := filepath.Join(dir, name)
		if fi, err := os.Stat(cand); err == nil && fi.Mode().IsRegular() {
			return cand
		}
	}
	return name
}

// envValue reads one KEY=VALUE from an environment list.
func envValue(env []string, key string) string {
	prefix := key + "="
	for _, kv := range env {
		if strings.HasPrefix(kv, prefix) {
			return strings.TrimPrefix(kv, prefix)
		}
	}
	return ""
}

// exitStatus turns a finished child into the shell's convention: the child's
// own code, or 128+signal when it was killed.
func exitStatus(ps *os.ProcessState) int {
	if code := ps.ExitCode(); code >= 0 {
		return code
	}
	if ws, ok := ps.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		return 128 + int(ws.Signal())
	}
	return 1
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
