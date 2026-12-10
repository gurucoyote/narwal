//go:build linux

package narwal

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// initEnv is the environment the internal helpers (__init, __exec, __forward)
// start with. The caller's environment stays outside: /proc/<pid>/environ of
// the helper is readable from inside the box, and a shell history is not the
// only thing living there (measured 08.12.2026: a fresh box could read
// CALDAV_PASSWORD from /proc/1/environ; kern closed the same leak in 0.62.0 by
// starting its PID 1 without the caller's environment). What a helper needs is
// where the store lives - NARWAL_ROOT, XDG_CACHE_HOME or HOME - and PATH to
// resolve the program's name the way the caller would.
func initEnv() []string {
	env := make([]string, 0, 4)
	for _, k := range []string{"PATH", "NARWAL_ROOT", "XDG_CACHE_HOME", "HOME", "AKMESH_PASTA_DEBUG"} {
		if v, ok := os.LookupEnv(k); ok {
			env = append(env, k+"="+v)
		}
	}
	return env
}

// launchBox is the one place that starts a box's process and keeps its
// bookkeeping: run, start and restart all end here, so a restarted box cannot
// drift away from a freshly run one.
func launchBox(dir, name, image, netMode string, argv []string, detach, autoRM bool, id string, stdin, stdout, stderr *os.File) int {
	return launch(dir, name, image, netMode, argv, detach, autoRM, id, false, stdin, stdout, stderr)
}

func launch(dir, name, image, netMode string, argv []string, detach, autoRM bool, id string, quiet bool, stdin, stdout, stderr *os.File) int {
	logFile, err := os.OpenFile(filepath.Join(dir, "log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		fmt.Fprintf(stderr, "narwal run: %v\n", err)
		return 1
	}
	defer logFile.Close()
	// The exit file exists from the first moment the box may be stopped. A stop
	// in the first milliseconds used to kill the init before it opened the file,
	// and a waiter could not tell a dead box from one that still runs (measured
	// 08.12.2026, through the API).
	if err := os.WriteFile(filepath.Join(dir, "exit"), nil, 0o644); err != nil {
		fmt.Fprintf(stderr, "narwal: %v\n", err)
		return 1
	}
	// A failed start must not take an existing box with it: start and restart
	// used to remove a box they had just failed to revive.
	preexisting := false
	if _, err := os.Stat(filepath.Join(dir, "status.json")); err == nil {
		preexisting = true
	}
	cleanup := func() {
		if !preexisting {
			os.RemoveAll(dir)
		}
	}

	// The user is resolved against the image here, before the namespace exists:
	// the ids have to be part of the mapping, and the mapping cannot grow later.
	spec, hasSpec := readSpecOf(dir)
	if hasSpec && spec.User != "" {
		ids, err := resolveUser(spec.Rootfs, spec.User)
		if err != nil {
			fmt.Fprintf(stderr, "narwal: %v\n", err)
			cleanup()
			return 125
		}
		spec.UID, spec.GID, spec.Groups = ids.UID, ids.GID, ids.Groups
		if err := writeSpec(dir, spec); err != nil {
			fmt.Fprintf(stderr, "narwal: %v\n", err)
			cleanup()
			return 125
		}
	}

	// A published port without a host port (docker's empty HostPort, narwal's
	// "0:BOX") gets its number here, before anything listens: the port is
	// recorded in spec.json, so "docker port" and inspect answer the number the
	// forwarder really uses.
	if hasSpec && hasRandomPort(spec.Ports) {
		ports, err := resolveRandomPorts(spec.Ports)
		if err != nil {
			fmt.Fprintf(stderr, "narwal: %v\n", err)
			cleanup()
			return 1
		}
		spec.Ports = ports
		if err := writeSpec(dir, spec); err != nil {
			fmt.Fprintf(stderr, "narwal: %v\n", err)
			cleanup()
			return 1
		}
	}

	// The re-exec has to name the entry point exactly as the running binary
	// expects it. os.Args[0] is useless here: the multicall dispatcher rewrites it
	// to the command name ("narwal") even though the file on disk is akmesh, and
	// a first attempt with os.Args[0] started the child with "__init", which the
	// dispatcher refused as an unknown command. /proc/self/exe is the file.
	exe := "/proc/self/exe"
	childArgs := selfArgs("__init", dir)
	// The helpers start with a scrubbed environment: /proc/1/environ is
	// readable from inside the box, and the caller's environment is where the
	// tokens and passwords live (measured 08.12.2026: CALDAV_PASSWORD sat in
	// clear text in /proc/1/environ of a fresh box; kern fixed the same leak in
	// its 0.62.0). The init needs the store location and a PATH to resolve the
	// program's name; nothing else of the caller's belongs here.
	// A box that runs in the foreground writes where the caller looks, and into
	// its log as well: "narwal logs NAME" works for a detached box and for one
	// that just ended, and a foreground run must not swallow the program's
	// output.
	var out, errOut io.Writer = logFile, logFile
	if !detach {
		out = io.MultiWriter(stdout, logFile)
		errOut = io.MultiWriter(stderr, logFile)
	}
	child := exec.Command(exe, childArgs...)
	child.Env = initEnv()
	// A detached box must not hold the caller's stdin: a harness that pipes its
	// own output would otherwise wait for the box to end (acmesh-vapx).
	if detach {
		if devNull, err := os.OpenFile("/dev/null", os.O_RDONLY, 0); err == nil {
			defer devNull.Close()
			child.Stdin = devNull
		} else {
			child.Stdin = stdin
		}
	} else {
		child.Stdin = stdin
	}
	child.Stdout = out
	child.Stderr = errOut
	// -t: the program in the box gets a terminal. The pair is opened there, in
	// the box's own /dev/pts, and the init relays it to the pipes wired above;
	// here only the caller's terminal and its size matter (narwal-bay). The
	// control pipe carries resizes down to the init.
	// A foreground -t carries the caller's terminal and its resizes through fd 3.
	// A detached -t has no terminal here: it gets a socket at the same place, and
	// the caller's terminal comes later, through "narwal attach" (narwal-zlq).
	var tc *ttyControl
	if spec.Tty && !detach {
		if !isTerminal(stdin) {
			fmt.Fprintf(stderr, "narwal run: %v\n", errNoTTY)
			cleanup()
			return 1
		}
		var ctrlR *os.File
		tc, ctrlR, err = startTTYControl(stdin)
		if err != nil {
			fmt.Fprintf(stderr, "narwal run: no terminal: %v\n", err)
			cleanup()
			return 1
		}
		child.ExtraFiles = append(child.ExtraFiles, ctrlR)
		defer ctrlR.Close()
		defer tc.stop()
	}
	if detach && (spec.Tty || spec.Stdin) {
		ln, err := listenConsole(dir)
		if err != nil {
			fmt.Fprintf(stderr, "narwal: no console socket: %v\n", err)
			cleanup()
			return 1
		}
		child.ExtraFiles = append(child.ExtraFiles, ln)
		defer ln.Close()
	}
	cloneFlags := uintptr(unix.CLONE_NEWUSER | unix.CLONE_NEWPID | unix.CLONE_NEWUTS |
		unix.CLONE_NEWIPC | unix.CLONE_NEWNS)
	if netMode == "none" || netMode == "boxnet" || netMode == "pasta" {
		cloneFlags |= unix.CLONE_NEWNET
	}
	uidMap, gidMap, setgroups, err := userNamespaceMappings(spec)
	if err != nil {
		fmt.Fprintf(stderr, "narwal: %v\n", err)
		cleanup()
		return 125
	}
	child.SysProcAttr = &syscall.SysProcAttr{
		Cloneflags:                 cloneFlags,
		UidMappings:                uidMap,
		GidMappings:                gidMap,
		GidMappingsEnableSetgroups: setgroups,
	}
	// pasta's resolver has to exist before the box starts: the box mounts it
	// read-only over /etc/resolv.conf during setup, and the image stays clean.
	if netMode == "pasta" {
		if err := writePastaResolv(dir); err != nil {
			fmt.Fprintf(stderr, "narwal: %v\n", err)
			cleanup()
			return 1
		}
	}
	if err := child.Start(); err != nil {
		fmt.Fprintf(stderr, "narwal: %v\n", err)
		cleanup()
		return 1
	}
	// The box's network namespace exists now, so the host end of its veth can
	// be created with the peer placed directly inside it. The box's init waits
	// for net-ready before configuring eth0.
	if netMode == "boxnet" {
		if spec, ok := readSpecOf(dir); ok {
			c, err := loadNetConfig(spec.NetName)
			if err == nil {
				// The name is recorded before the pair is created, so a
				// half-finished attach can still be cleaned up by releaseBoxNet.
				os.WriteFile(filepath.Join(dir, "veth"), []byte(hostVethName(name)+"\n"), 0o644)
				err = attachVeth(name, spec.NetIP, child.Process.Pid, c)
			}
			if err != nil {
				fmt.Fprintf(stderr, "narwal: %v\n", err)
				child.Process.Kill()
				child.Wait()
				releaseBoxNet(dir, name)
				return 1
			}
			os.WriteFile(filepath.Join(dir, "net-ready"), []byte("1\n"), 0o644)
			if c, err := loadNetConfig(spec.NetName); err == nil {
				writeHosts(&c, boxesDir())
			}
			if len(spec.Ports) > 0 {
				if err := publishPorts(dir, spec.NetIP, spec.Ports, child.Process.Pid, stderr); err != nil {
					fmt.Fprintf(stderr, "narwal: %v\n", err)
					child.Process.Kill()
					child.Wait()
					releaseBoxNet(dir, name)
					return 1
				}
			}
		}
	}

	if netMode == "pasta" {
		if spec, ok := readSpecOf(dir); ok {
			if err := startPasta(dir, child.Process.Pid, spec.Ports, stderr); err != nil {
				fmt.Fprintf(stderr, "narwal: %v\n", err)
				child.Process.Kill()
				child.Wait()
				cleanup()
				return 1
			}
		}
	}

	if id == "" {
		id = newID()
	}
	state := boxState{Name: name, ID: id, PID: child.Process.Pid, Image: image,
		ImageID: imageIDOf(image),
		Argv:    argv, Created: time.Now()}
	writeBoxState(dir, state)

	if detach {
		if !quiet {
			fmt.Fprintln(stdout, name)
		}
		go func() {
			child.Wait()
			releaseBoxNet(dir, name)
		}()
		return 0
	}
	err = child.Wait()
	code := exitCode(err)
	releaseBoxNet(dir, name)
	if autoRM {
		cleanup()
	} else {
		state.ExitCode, state.Exited = code, true
		writeBoxState(dir, state)
	}
	return code
}

// releaseBoxNet gives the box's address back and removes its veth once the box
// is gone. Idempotent: a stop after the box ended finds nothing to undo.
func releaseBoxNet(dir, name string) {
	spec, ok := readSpecOf(dir)
	if !ok || spec.Net != "boxnet" {
		if ok && spec.Net == "pasta" {
			stopPasta(dir, os.Stderr)
		}
		return
	}
	detachVeth(dir)
	os.Remove(filepath.Join(dir, "net-ready"))
	netName := spec.NetName
	if netName == "" {
		netName = defaultNetName
	}
	if err := withNetLock(netName, func(c *netConfig) error {
		releaseAddress(c, name)
		return nil
	}); err != nil {
		return
	}
	if c, err := loadNetConfig(netName); err == nil {
		writeHosts(&c, boxesDir())
	}
}

// runStart is "narwal start" and, with restart set, "narwal restart".
//
// The honest semantics: a box is a process, and its writable layer is not kept
// after the program ends (it is unmounted with the box). So starting again does
// not resume old state - it starts the same image, argv, environment, mounts and
// host name in a fresh layer, under the same name and the same ID. restart
// stops first if the box still runs.
func runStart(args []string, stdout, stderr *os.File, restart bool) int {
	verb := "start"
	if restart {
		verb = "restart"
	}
	if !onlyWords(verb, args, stderr) {
		return 2
	}
	if len(args) != 1 {
		fmt.Fprintf(stderr, "narwal %s: usage: narwal %s NAME\n", verb, verb)
		return 2
	}
	name := args[0]
	dir := boxDir(name)
	st, err := readBoxState(dir)
	if err != nil {
		fmt.Fprintf(stderr, "narwal %s: no such box %q\n", verb, name)
		return 1
	}
	spec, ok := readSpecOf(dir)
	if !ok {
		fmt.Fprintf(stderr, "narwal %s: %s has no spec.json any more\n", verb, name)
		return 1
	}
	// A boxnet box was given its address back when it ended; starting again
	// reserves the same name's address afresh, so a stale IP never travels.
	if spec.Net == "boxnet" {
		netName := spec.NetName
		if netName == "" {
			netName = defaultNetName
		}
		c, err := loadNetConfig(netName)
		if err != nil {
			fmt.Fprintf(stderr, "narwal %s: %v\n", verb, err)
			return 1
		}
		if err := ensureBridge(c); err != nil {
			fmt.Fprintf(stderr, "narwal %s: network %s: %v (run \"narwal net-init\" once as root)\n", verb, netName, err)
			return 1
		}
		if err := withNetLock(netName, func(c *netConfig) error {
			var aerr error
			spec.NetIP, aerr = allocate(c, name)
			return aerr
		}); err != nil {
			fmt.Fprintf(stderr, "narwal %s: %v\n", verb, err)
			return 1
		}
		spec.NetName = netName
		if err := writeSpec(dir, spec); err != nil {
			fmt.Fprintf(stderr, "narwal %s: %v\n", verb, err)
			return 1
		}
		if c, err := loadNetConfig(netName); err == nil {
			writeHosts(&c, boxesDir())
		}
	}
	running := false
	if _, done := readExitCode(dir); !done {
		running = boxAlive(st.PID)
	}
	if running {
		if !restart {
			fmt.Fprintf(stderr, "narwal start: %s is already running\n", name)
			return 1
		}
		if code := runStop([]string{name}, stdout, stderr, false); code != 0 {
			return code
		}
		// runStop removed the exit file; give the process a moment to go.
		time.Sleep(100 * time.Millisecond)
	}
	os.Remove(filepath.Join(dir, "exit"))
	spec.BoxDir = dir
	if err := os.WriteFile(filepath.Join(dir, "log"), nil, 0o644); err != nil {
		fmt.Fprintf(stderr, "narwal %s: %v\n", verb, err)
		return 1
	}
	return launch(dir, name, st.Image, spec.Net, spec.Argv, true, false, st.ID, true, os.Stdin, stdout, stderr)
}

// geteuid is os.Geteuid behind a variable: a unit test has to say which side of
// the root check it exercises, and the test runner is not root in CI.
var geteuid = os.Geteuid

// userNamespaceMappings maps the ids a box needs into its user namespace. Root
// needs one mapping; a named user needs its ids as well, and only a root host
// may add them, because an unprivileged user has a single id to give.
//
// setgroups is true whenever root writes the map itself: only then may the
// child clear the supplementary groups it inherited from the caller (measured
// 07.12.2026, narwal-88t). An unprivileged single mapping has to leave it
// false, or the kernel refuses to write gid_map at all.
func userNamespaceMappings(spec runSpec) (uidMap, gidMap []syscall.SysProcIDMap, setgroups bool, err error) {
	uidMap = []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getuid(), Size: 1}}
	gidMap = []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getgid(), Size: 1}}
	if spec.UID == 0 && spec.GID == 0 {
		return uidMap, gidMap, geteuid() == 0, nil
	}
	if spec.Userns == "keep-id" && geteuid() != 0 {
		// The box itself keeps the single mapping; the program gets the requested
		// id one namespace deeper (keepIDAttr), where that id maps onto 0.
		return uidMap, gidMap, false, nil
	}
	if geteuid() != 0 {
		return nil, nil, false, fmt.Errorf("user %q needs root on the host: an unprivileged user namespace can map one id, not 0 and %d", spec.User, spec.UID)
	}
	uidMap = []syscall.SysProcIDMap{{ContainerID: 0, HostID: 0, Size: 1}}
	gidMap = []syscall.SysProcIDMap{{ContainerID: 0, HostID: 0, Size: 1}}
	if spec.UID != 0 {
		uidMap = append(uidMap, syscall.SysProcIDMap{ContainerID: int(spec.UID), HostID: int(spec.UID), Size: 1})
	}
	// Every group of the account has to be in the map, or setgroups fails with
	// EINVAL when the box applies them (narwal-ley).
	for _, g := range append([]uint32{spec.GID}, spec.Groups...) {
		if g == 0 || gidMapped(gidMap, g) {
			continue
		}
		gidMap = append(gidMap, syscall.SysProcIDMap{ContainerID: int(g), HostID: int(g), Size: 1})
	}
	// setgroups is only allowed when the mapping was written by root; without
	// it the box could not take the supplementary groups of the account.
	return uidMap, gidMap, true, nil
}

func gidMapped(m []syscall.SysProcIDMap, gid uint32) bool {
	for _, e := range m {
		if e.ContainerID == int(gid) {
			return true
		}
	}
	return false
}
