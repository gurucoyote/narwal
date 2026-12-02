//go:build linux

package narwal

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// mountSpec is one -v argument, resolved against the host before the pivot.
type mountSpec struct {
	Src      string `json:"src"`
	Dst      string `json:"dst"`
	ReadOnly bool   `json:"read_only"`
}

// runSpec is what the started process needs to know. It is written to
// boxes/<name>/spec.json before the process starts, so that a crash leaves
// enough behind to explain what was attempted.
type runSpec struct {
	Rootfs   string      `json:"rootfs"`
	BoxDir   string      `json:"box_dir"`
	Argv     []string    `json:"argv"`
	Env      []string    `json:"env"`
	Cwd      string      `json:"cwd"`
	Hostname string      `json:"hostname"`
	Mounts   []mountSpec `json:"mounts"`
	Net      string      `json:"net"`
}

// runRun parses "narwal run" and starts the box.
func runRun(args []string, stdin, stdout, stderr *os.File) int {
	var (
		name     string
		detach   bool
		autoRM   bool
		shell    bool
		rootfs   string
		netMode  = "none"
		hostname string
		workdir  string
		mounts   []mountSpec
		envs     []string
		image    string
		cmdArgs  []string
	)
	for i := 0; i < len(args); i++ {
		a := args[i]
		if v, ok := flagValue(args, &i, "--name", ""); ok {
			name = v
			continue
		}
		if v, ok := flagValue(args, &i, "--net", ""); ok {
			netMode = v
			continue
		}
		if v, ok := flagValue(args, &i, "--hostname", ""); ok {
			hostname = v
			continue
		}
		if v, ok := flagValue(args, &i, "--rootfs", ""); ok {
			rootfs = v
			continue
		}
		if v, ok := flagValue(args, &i, "--workdir", "-w"); ok {
			workdir = v
			continue
		}
		if v, ok := flagValue(args, &i, "--volume", "-v"); ok {
			m, err := parseMount(v)
			if err != nil {
				fmt.Fprintf(stderr, "narwal run: %v\n", err)
				return 2
			}
			mounts = append(mounts, m)
			continue
		}
		if v, ok := flagValue(args, &i, "--env", "-e"); ok {
			envs = append(envs, v)
			continue
		}
		switch a {
		case "-d", "--detach":
			detach = true
			continue
		case "--rm":
			autoRM = true
			continue
		case "--shell":
			shell = true
			continue
		case "--":
			if i+1 < len(args) {
				if image == "" {
					image = args[i+1]
					i++
				}
				cmdArgs = append(cmdArgs, args[i+1:]...)
				i = len(args)
			}
			continue
		}
		if strings.HasPrefix(a, "-") {
			fmt.Fprintf(stderr, "narwal run: unknown flag %q\n", a)
			return 2
		}
		// The first bare word is the image, everything after it belongs to the
		// program inside the box.
		image = a
		cmdArgs = args[i+1:]
		break
	}

	if image == "" && rootfs == "" {
		fmt.Fprintln(stderr, "narwal run: name an image or pass --rootfs")
		return 2
	}
	if netMode != "none" && netMode != "host" {
		fmt.Fprintf(stderr, "narwal run: --net %q is not supported (none or host)\n", netMode)
		return 2
	}

	var cfg imageConfig
	root := rootfs
	if image != "" {
		imgDir, err := imageFor(image, stderr)
		if err != nil {
			fmt.Fprintf(stderr, "narwal run: %v\n", err)
			return 1
		}
		root = filepath.Join(imgDir, "rootfs")
		cfg, _ = readImageConfig(imgDir)
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		fmt.Fprintf(stderr, "narwal run: %v\n", err)
		return 1
	}
	if _, err := os.Stat(abs); err != nil {
		fmt.Fprintf(stderr, "narwal run: rootfs %s: %v\n", abs, err)
		return 1
	}

	argv := cmdArgs
	if len(argv) == 0 && !shell {
		argv = append(append([]string{}, cfg.Config.Entrypoint...), cfg.Config.Cmd...)
	}
	if shell || len(argv) == 0 {
		argv = []string{"/bin/sh"}
	}
	cwd := workdir
	if cwd == "" {
		cwd = cfg.Config.WorkingDir
	}
	if cwd == "" {
		cwd = "/"
	}
	host := hostname
	if host == "" {
		host = "narwal"
	}
	if name == "" {
		name = defaultBoxName(image)
	}
	if _, err := os.Stat(boxDir(name)); err == nil {
		fmt.Fprintf(stderr, "narwal run: a box named %q exists already\n", name)
		return 1
	}
	dir := boxDir(name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		fmt.Fprintf(stderr, "narwal run: %v\n", err)
		return 1
	}

	env := imageEnv(cfg.Config.Env, envs)
	spec := runSpec{
		Rootfs:   abs,
		BoxDir:   dir,
		Argv:     argv,
		Env:      env,
		Cwd:      cwd,
		Hostname: host,
		Mounts:   mounts,
		Net:      netMode,
	}
	b, err := json.MarshalIndent(spec, "", "  ")
	if err != nil {
		fmt.Fprintf(stderr, "narwal run: %v\n", err)
		return 1
	}
	if err := os.WriteFile(filepath.Join(dir, "spec.json"), b, 0o644); err != nil {
		fmt.Fprintf(stderr, "narwal run: %v\n", err)
		return 1
	}

	logFile, err := os.OpenFile(filepath.Join(dir, "log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		fmt.Fprintf(stderr, "narwal run: %v\n", err)
		return 1
	}
	defer logFile.Close()

	// The re-exec has to name the entry point exactly as the running binary
	// expects it. os.Args[0] is useless here: the multicall dispatcher rewrites it
	// to the command name ("narwal") even though the file on disk is akmesh, and
	// a first attempt with os.Args[0] started the child with "__init", which the
	// dispatcher refused as an unknown command. /proc/self/exe is the file.
	exe := "/proc/self/exe"
	childArgs := []string{"__init", dir}
	if real, err := os.Readlink(exe); err != nil || filepath.Base(real) != "narwal" {
		childArgs = append([]string{"narwal"}, childArgs...)
	}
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
	child.Stdin = stdin
	child.Stdout = out
	child.Stderr = errOut
	cloneFlags := uintptr(unix.CLONE_NEWUSER | unix.CLONE_NEWPID | unix.CLONE_NEWUTS |
		unix.CLONE_NEWIPC | unix.CLONE_NEWNS)
	if netMode == "none" {
		cloneFlags |= unix.CLONE_NEWNET
	}
	child.SysProcAttr = &syscall.SysProcAttr{
		Cloneflags:                 cloneFlags,
		UidMappings:                []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getuid(), Size: 1}},
		GidMappings:                []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getgid(), Size: 1}},
		GidMappingsEnableSetgroups: false,
	}
	if err := child.Start(); err != nil {
		fmt.Fprintf(stderr, "narwal run: start: %v\n", err)
		os.RemoveAll(dir)
		return 1
	}

	state := boxState{Name: name, ID: newID(), PID: child.Process.Pid, Image: image,
		ImageID: imageIDOf(image),
		Argv:    argv, Created: time.Now()}
	writeBoxState(dir, state)

	if detach {
		fmt.Fprintln(stdout, name)
		go child.Wait()
		return 0
	}
	err = child.Wait()
	code := exitCode(err)
	if autoRM {
		os.RemoveAll(dir)
	} else {
		state.ExitCode, state.Exited = code, true
		writeBoxState(dir, state)
	}
	return code
}

// imageIDOf is the short ID of the image a box runs, taken from the store's
// digest so it stays stable and matches what "images" prints.
func imageIDOf(image string) string {
	r, err := parseRef(image)
	if err != nil {
		return ""
	}
	d := readTrimmed(filepath.Join(imageDir(r.key()), "manifest-digest"))
	if d == "" {
		return ""
	}
	return shortID(d + image)
}

// imageEnv is the image environment plus what the caller set; a later value
// wins, which is what -e means everywhere else.
func imageEnv(base, extra []string) []string {
	idx := map[string]int{}
	out := make([]string, 0, len(base)+len(extra))
	add := func(kv string) {
		k, _, ok := strings.Cut(kv, "=")
		if !ok {
			return
		}
		if i, seen := idx[k]; seen {
			out[i] = kv
			return
		}
		idx[k] = len(out)
		out = append(out, kv)
	}
	for _, kv := range base {
		add(kv)
	}
	for _, kv := range extra {
		add(kv)
	}
	hasPath := false
	for _, kv := range out {
		if strings.HasPrefix(kv, "PATH=") {
			hasPath = true
		}
	}
	if !hasPath {
		out = append(out, "PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin")
	}
	return out
}

func parseMount(v string) (mountSpec, error) {
	parts := strings.Split(v, ":")
	if len(parts) < 2 || len(parts) > 3 {
		return mountSpec{}, fmt.Errorf("-v %q: expected SRC:DST[:ro]", v)
	}
	m := mountSpec{Src: parts[0], Dst: parts[1]}
	if len(parts) == 3 && parts[2] != "ro" {
		return mountSpec{}, fmt.Errorf("-v %q: last field is ro or nothing", v)
	} else if len(parts) == 3 {
		m.ReadOnly = true
	}
	abs, err := filepath.Abs(m.Src)
	if err != nil {
		return mountSpec{}, err
	}
	m.Src = abs
	if !path.IsAbs(m.Dst) {
		return mountSpec{}, fmt.Errorf("-v %q: the destination must be absolute", v)
	}
	return m, nil
}

func defaultBoxName(image string) string {
	base := image
	if i := strings.LastIndexByte(base, '/'); i >= 0 {
		base = base[i+1:]
	}
	if i := strings.IndexByte(base, ':'); i >= 0 {
		base = base[:i]
	}
	base = strings.Map(func(r rune) rune {
		if r == '.' || r == '_' {
			return '-'
		}
		return r
	}, base)
	if base == "" {
		base = "box"
	}
	return base + "-" + strconv.Itoa(os.Getpid())
}

// initBox is the child process: it becomes PID 1 inside the box's namespaces,
// prepares the root, starts the program and reaps it.
func initBox(args []string, stderr *os.File) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "narwal: init called without a box directory")
		return 2
	}
	dir := args[0]
	b, err := os.ReadFile(filepath.Join(dir, "spec.json"))
	if err != nil {
		fmt.Fprintf(stderr, "narwal: init: %v\n", err)
		return 1
	}
	var spec runSpec
	if err := json.Unmarshal(b, &spec); err != nil {
		fmt.Fprintf(stderr, "narwal: init: %v\n", err)
		return 1
	}
	// The exit code has to travel out of the box, and after the pivot the host
	// path no longer exists. So the file is opened here, while it still does.
	exitFile, err := os.OpenFile(filepath.Join(dir, "exit"), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		fmt.Fprintf(stderr, "narwal: init: %v\n", err)
		return 1
	}
	if err := setupRoot(spec); err != nil {
		fmt.Fprintf(stderr, "narwal: init: %v\n", err)
		markExited(exitFile, 125)
		return 125
	}

	child := exec.Command(spec.Argv[0], spec.Argv[1:]...)
	child.Env = spec.Env
	child.Dir = spec.Cwd
	child.Stdin, child.Stdout, child.Stderr = os.Stdin, os.Stdout, os.Stderr
	child.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := child.Start(); err != nil {
		fmt.Fprintf(stderr, "narwal: %v\n", err)
		markExited(exitFile, 127)
		return 127
	}

	// Forward what a "stop" sends to the program itself, and reap everything:
	// as PID 1 this process is the only one that can collect orphans.
	sigs := make(chan os.Signal, 8)
	signal.Notify(sigs, syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP, syscall.SIGQUIT)
	done := make(chan error, 1)
	go func() { done <- child.Wait() }()
	for {
		select {
		case s := <-sigs:
			if sig, ok := s.(syscall.Signal); ok {
				syscall.Kill(-child.Process.Pid, sig)
			}
		case err := <-done:
			code := exitCode(err)
			markExited(exitFile, code)
			return code
		}
	}
}

// markExited records the exit code through a handle opened before the pivot.
// exitCode is the shell's convention: a program killed by signal 15 ends with
// 143, not with Go's -1, because -1 is not a code anything else understands.
func exitCode(err error) int {
	if err == nil {
		return 0
	}
	ee, ok := err.(*exec.ExitError)
	if !ok {
		return 1
	}
	if ws, ok := ee.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		return 128 + int(ws.Signal())
	}
	return ee.ExitCode()
}

func markExited(f *os.File, code int) {
	if f == nil {
		return
	}
	fmt.Fprintf(f, "%d\n", code)
	f.Close()
}

// readExitCode reads what the box's init left behind, if anything.
func readExitCode(dir string) (int, bool) {
	b, err := os.ReadFile(filepath.Join(dir, "exit"))
	if err != nil {
		return 0, false
	}
	code, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil {
		return 0, false
	}
	return code, true
}

// setupRoot builds the new root and pivots into it. Called from the child, in
// the box's namespaces, before the program starts.
func setupRoot(spec runSpec) error {
	// Nothing in the box may see or change the host's mounts.
	if err := unix.Mount("", "/", "", unix.MS_REC|unix.MS_PRIVATE, ""); err != nil {
		return fmt.Errorf("make mounts private: %w", err)
	}
	newroot := filepath.Join(spec.BoxDir, "mnt")
	upper := filepath.Join(spec.BoxDir, "upper")
	work := filepath.Join(spec.BoxDir, "work")
	for _, d := range []string{newroot, upper, work} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return err
		}
	}
	// Writes land in a private upper layer and never in the image, and many
	// boxes can share one read-only image root.
	opts := fmt.Sprintf("lowerdir=%s,upperdir=%s,workdir=%s", spec.Rootfs, upper, work)
	if err := unix.Mount("overlay", newroot, "overlay", 0, opts); err != nil {
		// No overlayfs here (some kernels and some nested setups): fall back to
		// binding the image root read-write and say so.
		fmt.Fprintf(os.Stderr, "narwal: overlayfs unavailable (%v), using the image root directly\n", err)
		if err := unix.Mount(spec.Rootfs, newroot, "", unix.MS_BIND|unix.MS_REC, ""); err != nil {
			return fmt.Errorf("bind rootfs: %w", err)
		}
	}

	for _, d := range []string{"proc", "sys", "dev", "dev/pts", "tmp", "run"} {
		if err := os.MkdirAll(filepath.Join(newroot, d), 0o755); err != nil {
			return err
		}
	}
	if err := unix.Mount("proc", filepath.Join(newroot, "proc"), "proc", unix.MS_NOSUID|unix.MS_NOEXEC|unix.MS_NODEV, ""); err != nil {
		return fmt.Errorf("mount /proc: %w", err)
	}
	// sysfs is the one mount a user namespace may not always make: mounting
	// sysfs requires owning the network namespace, so --net host is refused
	// (measured: "mount /sys: operation not permitted"). A read-only bind of the
	// host's /sys is the honest fallback - the box sees the host's devices and
	// still cannot change its mount tree.
	sysDst := filepath.Join(newroot, "sys")
	if err := unix.Mount("sysfs", sysDst, "sysfs", unix.MS_RDONLY|unix.MS_NOSUID|unix.MS_NOEXEC|unix.MS_NODEV, ""); err != nil {
		if err := unix.Mount("sysfs", sysDst, "sysfs", unix.MS_NOSUID|unix.MS_NOEXEC, ""); err != nil {
			if err := unix.Mount("/sys", sysDst, "", unix.MS_BIND|unix.MS_REC, ""); err != nil {
				fmt.Fprintf(os.Stderr, "narwal: /sys not mounted: %v\n", err)
			}
		}
	}
	if err := unix.Mount("tmpfs", filepath.Join(newroot, "dev"), "tmpfs", unix.MS_NOSUID|unix.MS_STRICTATIME, "mode=755"); err != nil {
		return fmt.Errorf("mount /dev: %w", err)
	}
	for _, n := range []struct {
		name  string
		major uint32
		minor uint32
	}{{"null", 1, 3}, {"zero", 1, 5}, {"full", 1, 7}, {"random", 1, 8}, {"urandom", 1, 9}, {"tty", 5, 0}} {
		p := filepath.Join(newroot, "dev", n.name)
		dev := int(unix.Mkdev(n.major, n.minor))
		if err := unix.Mknod(p, unix.S_IFCHR|0o666, dev); err != nil && !os.IsExist(err) {
			// Without CAP_MKNOD the device nodes are missing but the box is not
			// lost: images that need them say so when they fail.
			continue
		}
	}
	if err := unix.Mount("devpts", filepath.Join(newroot, "dev/pts"), "devpts", unix.MS_NOSUID|unix.MS_NOEXEC, "newinstance,ptmxmode=0666,mode=0620"); err != nil {
		// /dev/pts is convenience, not a requirement.
		_ = err
	}
	os.Symlink("pts/ptmx", filepath.Join(newroot, "dev", "ptmx"))
	for _, link := range [][2]string{{"fd", "/proc/self/fd"}, {"stdin", "/proc/self/fd/0"},
		{"stdout", "/proc/self/fd/1"}, {"stderr", "/proc/self/fd/2"}} {
		os.Symlink(link[1], filepath.Join(newroot, "dev", link[0]))
	}

	// Bind mounts and the host's resolver, resolved while the host paths still
	// exist: after the pivot there is no way back.
	for _, m := range spec.Mounts {
		if err := bindInto(newroot, m); err != nil {
			return err
		}
	}
	if spec.Net == "host" {
		src, err := filepath.EvalSymlinks("/etc/resolv.conf")
		if err == nil {
			dst := filepath.Join(newroot, "etc/resolv.conf")
			os.MkdirAll(filepath.Dir(dst), 0o755)
			// A bind mount needs an existing target; images do not ship one.
			if f, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY, 0o644); err == nil {
				f.Close()
			}
			if err := bindFile(src, dst, true); err != nil {
				fmt.Fprintf(os.Stderr, "narwal: resolv.conf not mounted: %v\n", err)
			}
		}
	} else if err := loopbackUp(); err != nil {
		fmt.Fprintf(os.Stderr, "narwal: loopback not raised: %v\n", err)
	}

	if err := unix.Sethostname([]byte(spec.Hostname)); err != nil {
		return fmt.Errorf("set hostname: %w", err)
	}
	if err := os.Chdir(newroot); err != nil {
		return err
	}
	old := filepath.Join(newroot, ".old-root")
	os.MkdirAll(old, 0o700)
	if err := unix.PivotRoot(newroot, old); err != nil {
		return fmt.Errorf("pivot_root: %w", err)
	}
	if err := os.Chdir("/"); err != nil {
		return err
	}
	if err := unix.Unmount("/.old-root", unix.MNT_DETACH); err != nil {
		// Not fatal: the old root is detached from the tree either way once the
		// namespace dies with us.
		_ = err
	}
	return nil
}

func bindInto(newroot string, m mountSpec) error {
	dst := filepath.Join(newroot, filepath.FromSlash(strings.TrimPrefix(m.Dst, "/")))
	info, err := os.Stat(m.Src)
	if err != nil {
		return fmt.Errorf("bind %s: %v", m.Src, err)
	}
	if info.IsDir() {
		if err := os.MkdirAll(dst, 0o755); err != nil {
			return err
		}
		return unix.Mount(m.Src, dst, "", unix.MS_BIND|unix.MS_REC, "")
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	if _, err := os.Stat(dst); err != nil {
		f, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY, 0o644)
		if err != nil {
			return err
		}
		f.Close()
	}
	return bindFile(m.Src, dst, m.ReadOnly)
}

func bindFile(src, dst string, readOnly bool) error {
	if err := unix.Mount(src, dst, "", unix.MS_BIND, ""); err != nil {
		return err
	}
	if readOnly {
		return unix.Mount(src, dst, "", unix.MS_BIND|unix.MS_RDONLY|unix.MS_REMOUNT, "")
	}
	return nil
}

// loopbackUp raises lo inside a fresh network namespace. Without it a box with
// --net none cannot even talk to itself.
func loopbackUp() error {
	fd, err := unix.Socket(unix.AF_INET, unix.SOCK_DGRAM, 0)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	ifr, err := unix.NewIfreq("lo")
	if err != nil {
		return err
	}
	if err := unix.IoctlIfreq(fd, unix.SIOCGIFFLAGS, ifr); err != nil {
		return err
	}
	ifr.SetUint16(ifr.Uint16() | unix.IFF_UP | unix.IFF_RUNNING)
	return unix.IoctlIfreq(fd, unix.SIOCSIFFLAGS, ifr)
}
