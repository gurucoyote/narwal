//go:build linux

package narwal

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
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
	NetName  string      `json:"net_name,omitempty"`
	NetIP    string      `json:"net_ip,omitempty"`
	Ports    []string    `json:"ports,omitempty"`
	// User is "uid", "uid:gid", "name" or "name:group"; empty means root.
	User string `json:"user,omitempty"`
	// Health is the check the box inherited from its image or got on the
	// command line; nil or NONE means there is none.
	Health *healthSpec `json:"health,omitempty"`
	// UID, GID and Groups are the resolved form of User, written by the parent
	// before the box starts: the user namespace has to map these ids, and the
	// mapping cannot change afterwards.
	UID    uint32   `json:"uid,omitempty"`
	GID    uint32   `json:"gid,omitempty"`
	Groups []uint32 `json:"groups,omitempty"`
	// Userns is "keep-id" when the box should run as the requested id although
	// the host user cannot map a second one: the requested id is mapped onto the
	// caller instead of id 0. Then there is no root inside the box.
	Userns string `json:"userns,omitempty"`
	// Seccomp is "" for the deny list narwal installs (deniedSyscalls), "off" to
	// leave the box with the kernel's own rules only.
	Seccomp string `json:"seccomp,omitempty"`
	// Labels are the box's own; the API filters on them and a tool finds its
	// boxes again by them, the way docker's label filter works.
	Labels map[string]string `json:"labels,omitempty"`
	// Tty asks for a terminal on the program's stdio. A detached box holds it and
	// offers it on a socket, so "narwal attach" can take it later.
	Tty bool `json:"tty,omitempty"`
	// Stdin is docker's OpenStdin: the program's stdin stays open after a
	// detached start, and "narwal attach" writes into it. A box with a terminal
	// has it by definition - typing has to arrive somewhere.
	Stdin bool `json:"stdin,omitempty"`
}

// runRun parses "narwal run" and starts the box.
func runRun(args []string, stdin, stdout, stderr *os.File) int {
	var (
		name      string
		detach    bool
		tty       bool
		stdinOpen bool
		autoRM    bool
		shell     bool
		rootfs    string
		netMode   = "none"
		hostname  string
		workdir   string
		mounts    []mountSpec
		envs      []string
		ports     []string
		network   = defaultNetName
		userFlag  string
		userns    string
		seccomp   string
		labels    map[string]string
		image     string
		cmdArgs   []string

		healthCmd         string
		healthCmdSet      bool
		healthInterval    time.Duration
		healthTimeout     time.Duration
		healthStartPeriod time.Duration
		healthStartInterv time.Duration
		healthRetries     int
		healthRetriesSet  bool
		noHealth          bool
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
		if v, ok := flagValue(args, &i, "--user", "-u"); ok {
			userFlag = v
			continue
		}
		if v, ok := flagValue(args, &i, "--userns", ""); ok {
			userns = v
			continue
		}
		if v, ok := flagValue(args, &i, "--seccomp", ""); ok {
			seccomp = v
			continue
		}
		if v, ok := flagValue(args, &i, "--label", "-l"); ok {
			k, val, ok2 := strings.Cut(v, "=")
			if !ok2 || k == "" {
				fmt.Fprintf(stderr, "narwal run: --label %q is not key=value\n", v)
				return 2
			}
			if labels == nil {
				labels = map[string]string{}
			}
			labels[k] = val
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
		if v, ok := flagValue(args, &i, "--publish", "-p"); ok {
			ports = append(ports, v)
			continue
		}
		if v, ok := flagValue(args, &i, "--network", ""); ok {
			network = v
			continue
		}
		if v, ok := flagValue(args, &i, "--health-cmd", ""); ok {
			healthCmd, healthCmdSet = v, true
			continue
		}
		if v, ok := flagValue(args, &i, "--health-interval", ""); ok {
			d, err := parseHealthDuration("--health-interval", v)
			if err != nil {
				fmt.Fprintf(stderr, "narwal run: %v\n", err)
				return 2
			}
			healthInterval = d
			continue
		}
		if v, ok := flagValue(args, &i, "--health-timeout", ""); ok {
			d, err := parseHealthDuration("--health-timeout", v)
			if err != nil {
				fmt.Fprintf(stderr, "narwal run: %v\n", err)
				return 2
			}
			healthTimeout = d
			continue
		}
		if v, ok := flagValue(args, &i, "--health-start-period", ""); ok {
			d, err := parseHealthDuration("--health-start-period", v)
			if err != nil {
				fmt.Fprintf(stderr, "narwal run: %v\n", err)
				return 2
			}
			healthStartPeriod = d
			continue
		}
		if v, ok := flagValue(args, &i, "--health-start-interval", ""); ok {
			d, err := parseHealthDuration("--health-start-interval", v)
			if err != nil {
				fmt.Fprintf(stderr, "narwal run: %v\n", err)
				return 2
			}
			healthStartInterv = d
			continue
		}
		if v, ok := flagValue(args, &i, "--health-retries", ""); ok {
			n, err := strconv.Atoi(v)
			if err != nil || n <= 0 {
				fmt.Fprintf(stderr, "narwal run: --health-retries needs a positive number, not %q\n", v)
				return 2
			}
			healthRetries, healthRetriesSet = n, true
			continue
		}
		switch a {
		case "-d", "--detach":
			detach = true
			continue
		case "-t", "--tty", "-it", "-ti":
			tty = true
			continue
		case "-i", "--interactive":
			// A foreground run passes the caller's stdin through anyway; with -d
			// this is what keeps the program's stdin open for "narwal attach"
			// (docker's OpenStdin, and the same flag in docker compose).
			stdinOpen = true
			continue
		case "--rm":
			autoRM = true
			continue
		case "--no-healthcheck":
			noHealth = true
			continue
		case "--shell":
			shell = true
			continue
		case "--":
			if i+1 < len(args) {
				if image == "" && rootfs == "" {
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
		// program inside the box. With --rootfs there is no image to name, so
		// the bare word is the program itself; taking it as an image made
		// "narwal run --rootfs DIR /opt/x/chrome" try to pull
		// docker.io//opt/x/chrome:latest (measured 09.12.2026).
		if rootfs != "" {
			cmdArgs = args[i:]
			break
		}
		image = a
		cmdArgs = args[i+1:]
		break
	}

	if image == "" && rootfs == "" {
		fmt.Fprintln(stderr, "narwal run: name an image or pass --rootfs")
		return 2
	}
	// -d -t is allowed since attach exists: the init holds the master and offers
	// it on a socket in the box directory, so a reader can come later. What is
	// still refused is -t without any terminal at all on this side: that is not a
	// detached box, that is a pipe being told it is a terminal.
	if tty && !detach && !isTerminal(stdin) {
		fmt.Fprintf(stderr, "narwal run: -t needs a terminal on stdin: %v\n", errNoTTY)
		return 1
	}
	if netMode != "none" && netMode != "host" && netMode != "boxnet" && netMode != "pasta" {
		fmt.Fprintf(stderr, "narwal run: --net %q is not supported (none, host, boxnet or pasta)\n", netMode)
		return 2
	}
	if netMode == "pasta" {
		// Fail before the box exists: a box without the network it was promised
		// is worse than a clear refusal (acmesh-vapx).
		if _, err := pastaPath(); err != nil {
			fmt.Fprintf(stderr, "narwal run: %v\n", err)
			return 1
		}
	}
	if netMode == "boxnet" && os.Geteuid() != 0 {
		fmt.Fprintln(stderr, "narwal run: --net boxnet needs root on the host (bridge and veth); use --net none, --net host or --net pasta without root")
		return 1
	}
	// Only keep-id is a namespace mode narwal has: it decides which id the box
	// runs as, and anything else would only rename the default one. "fail" is
	// the strict reading: refuse a box whose id cannot be mapped instead of
	// switching to keep-id.
	if userns != "" && userns != "keep-id" && userns != "fail" {
		fmt.Fprintf(stderr, "narwal run: --userns %q is not supported (keep-id, fail)\n", userns)
		return 2
	}
	if seccomp != "" && seccomp != "deny" && seccomp != "off" {
		fmt.Fprintf(stderr, "narwal run: --seccomp %q is not supported (deny, off)\n", seccomp)
		return 2
	}
	if seccomp == "off" {
		fmt.Fprintln(stderr, "narwal run: --seccomp=off: the box may load kernel modules, trace processes and change namespaces")
	}
	if userns == "keep-id" && os.Geteuid() == 0 {
		// Say it instead of doing nothing quietly: as root every id is mapped
		// 1:1 already, so the flag cannot change what the box sees.
		fmt.Fprintln(stderr, "narwal run: as root every id is mapped 1:1, so --userns keep-id changes nothing")
	}
	if strings.ContainsAny(network, "/: ") || network == "" || network == "." || network == ".." {
		fmt.Fprintf(stderr, "narwal run: %q is not a valid network name\n", network)
		return 2
	}
	if network != defaultNetName && netMode != "boxnet" {
		fmt.Fprintln(stderr, "narwal run: --network needs --net boxnet")
		return 2
	}
	if len(ports) > 0 {
		if netMode != "boxnet" && netMode != "pasta" {
			fmt.Fprintln(stderr, "narwal run: -p needs --net boxnet")
			return 2
		}
		for _, p := range ports {
			if _, _, _, _, err := splitPort(p); err != nil {
				fmt.Fprintf(stderr, "narwal run: %v\n", err)
				return 2
			}
		}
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
	host := boxHostname(hostname)
	if name == "" {
		name = defaultBoxName(image)
	}
	if err := validName("box", name); err != nil {
		fmt.Fprintf(stderr, "narwal run: %v\n", err)
		return 2
	}
	if _, err := os.Stat(boxDir(name)); err == nil {
		// A directory without status.json is a leftover from a run that failed
		// before the box existed. It used to block the name for good: run said
		// "exists already" and rm refused to touch it.
		if _, err := readBoxState(boxDir(name)); err != nil {
			if err := os.RemoveAll(boxDir(name)); err != nil {
				fmt.Fprintf(stderr, "narwal run: leftover box directory %s: %v\n", boxDir(name), err)
				return 1
			}
		} else {
			fmt.Fprintf(stderr, "narwal run: a box named %q exists already\n", name)
			return 1
		}
	}
	dir := boxDir(name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		fmt.Fprintf(stderr, "narwal run: %v\n", err)
		return 1
	}

	// A boxnet box gets its address before the process starts, under the
	// network's lock, so two parallel runs cannot draw the same one.
	var netName, netIP string
	if netMode == "boxnet" {
		netName = network
		if _, err := os.Stat(netConfigPath(netName)); err != nil {
			fmt.Fprintf(stderr, "narwal run: network %q is not set up; run \"narwal net-init --net %s\" once as root\n", netName, netName)
			return 1
		}
		c, err := loadNetConfig(netName)
		if err != nil {
			fmt.Fprintf(stderr, "narwal run: %v\n", err)
			os.RemoveAll(dir)
			return 1
		}
		if err := ensureBridge(c); err != nil {
			fmt.Fprintf(stderr, "narwal run: network %s: %v (run \"narwal net-init\" once as root)\n", netName, err)
			os.RemoveAll(dir)
			return 1
		}
		// A box whose parent exited long ago still holds its address; give the
		// stale ones back before asking for a new one.
		reconcileNet(netName)
		if err := withNetLock(netName, func(c *netConfig) error {
			netIP, err = allocate(c, name)
			return err
		}); err != nil {
			fmt.Fprintf(stderr, "narwal run: %v\n", err)
			os.RemoveAll(dir)
			return 1
		}
		if c, err := loadNetConfig(netName); err == nil {
			writeHosts(&c, boxesDir())
		}
	}

	// The flag wins over the image, the way docker does it.
	user := cfg.Config.User
	if userFlag != "" {
		user = userFlag
	}

	// An unprivileged caller has exactly one id in its namespace. Naming another
	// one - by flag or by the image's USER - used to end in a refusal; keep-id is
	// what makes such a box run at all, so it becomes the default. --userns=fail
	// keeps the old strictness for whoever would rather stop than guess.
	ids, err := resolveUser(abs, user)
	if mode, auto := usernsFor(userns, ids, os.Geteuid(), err); mode != userns {
		userns = mode
		if auto {
			fmt.Fprintf(stderr, "narwal run: keep-id: the box runs as uid %d, the one id this host maps\n", ids.UID)
		}
	}

	env := imageEnv(cfg.Config.Env, envs)
	health, err := healthFromFlags(healthSpecFromImage(cfg.Config.Healthcheck),
		healthCmd, healthCmdSet, healthInterval, healthTimeout, healthStartPeriod, healthStartInterv,
		healthRetries, healthRetriesSet, noHealth)
	if err != nil {
		fmt.Fprintf(stderr, "narwal run: %v\n", err)
		return 2
	}
	var boxHealth *healthSpec
	if health.enabled() {
		withDefaults := health.withDefaults()
		boxHealth = &withDefaults
	}
	spec := runSpec{
		Rootfs:   abs,
		BoxDir:   dir,
		Argv:     argv,
		Env:      env,
		Cwd:      cwd,
		Hostname: host,
		Mounts:   mounts,
		Net:      netMode,
		NetName:  netName,
		NetIP:    netIP,
		Ports:    ports,
		User:     user,
		Userns:   userns,
		Seccomp:  seccomp,
		Labels:   labels,
		Tty:      tty,
		Stdin:    stdinOpen || tty,
		Health:   boxHealth,
	}
	if err := writeSpec(dir, spec); err != nil {
		fmt.Fprintf(stderr, "narwal run: %v\n", err)
		return 1
	}

	return launchBox(dir, name, image, spec.Net, argv, detach, autoRM, "", stdin, stdout, stderr)
}

// usernsFor decides the namespace mode for a box: keep-id when an unprivileged
// caller names an id its namespace cannot hold, whatever the caller asked for
// otherwise, and nothing at all by default. The bool says the mode is a decision
// rather than the caller's word - only such a decision gets a message.
func usernsFor(requested string, ids userIDs, euid int, resolveErr error) (string, bool) {
	if requested != "" || resolveErr != nil || euid == 0 || ids.isRoot() {
		return requested, false
	}
	return "keep-id", true
}

// writeSpec puts the box's start parameters on disk before the process starts,
// so that a crash still leaves behind what was attempted - and so that start
// and restart have one shape to read.
func writeSpec(dir string, spec runSpec) error {
	b, err := json.MarshalIndent(spec, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "spec.json"), b, 0o644)
}

// imageIDOf is the short ID of the image a box runs, taken from the store's
// digest so it stays stable and matches what "images" prints.
func imageIDOf(image string) string {
	r, err := parseRef(image)
	if err != nil {
		return ""
	}
	d := readTrimmed(filepath.Join(imageDirResolved(r.key()), "manifest-digest"))
	if d == "" {
		return ""
	}
	return shortID(d)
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
	return parseMountIn(v, "")
}

// parseMountIn is parseMount with a base for relative sources: "-v" uses the
// shell's directory (base ""), compose uses the directory of its file.
func parseMountIn(v, base string) (mountSpec, error) {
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
	if base != "" && !filepath.IsAbs(m.Src) {
		m.Src = filepath.Join(base, m.Src)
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
	// The health report is written from inside the box, but read by the host.
	// The box directory is opened here, before the pivot, because afterwards
	// the host path is gone; openat and renameat keep the writes atomic through
	// the fd that survives the pivot.
	// The console socket is removed through this handle when the box ends: the
	// path in the box directory is gone after the pivot, the fd is not.
	consoleDirFD := -1
	if spec.Tty {
		if fd, err := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0); err == nil {
			consoleDirFD = fd
			defer unix.Close(consoleDirFD)
			defer unix.Unlinkat(consoleDirFD, consoleSock, 0)
		}
	}
	healthFD := -1
	if spec.Health.enabled() {
		if fd, err := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0); err == nil {
			healthFD = fd
		}
	}
	// A stop can arrive before the program exists: "run -d" returns the moment
	// the init starts, and a stop right after used to kill the init while it was
	// still building the root - the exit file stayed empty and whoever waited
	// for the box waited forever (measured 08.12.2026 through the API). So the
	// handler goes on before the setup, and a stop it catches before the program
	// runs ends the init with the shell's code for that signal.
	var programStarted atomic.Bool
	earlyStops := make(chan os.Signal, 4)
	signal.Notify(earlyStops, syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP, syscall.SIGQUIT)
	go func() {
		for s := range earlyStops {
			if programStarted.Load() {
				continue // the main loop forwards it to the program
			}
			sig, ok := s.(syscall.Signal)
			if !ok {
				continue
			}
			markExited(exitFile, 128+int(sig))
			os.Exit(128 + int(sig))
		}
	}()
	// A box in the bridge network has to wait until the host attached its
	// veth, and then configures the interface itself - it owns the namespace.
	if spec.Net == "boxnet" {
		if err := waitNetReady(dir, 10*time.Second); err != nil {
			fmt.Fprintf(stderr, "narwal: init: %v\n", err)
			markExited(exitFile, 125)
			return 125
		}
		if err := configureBoxNet(spec); err != nil {
			fmt.Fprintf(stderr, "narwal: init: %v\n", err)
			markExited(exitFile, 125)
			return 125
		}
	}
	if err := setupRoot(spec); err != nil {
		fmt.Fprintf(stderr, "narwal: init: %v\n", err)
		markExited(exitFile, 125)
		return 125
	}
	// The filter goes on after the setup (mounts, pivot, the init's own file
	// work) and before the program: everything the program starts inherits it.
	if spec.Seccomp != "off" {
		if err := installSeccomp(); err != nil {
			fmt.Fprintf(stderr, "narwal: init: %v\n", err)
			markExited(exitFile, 125)
			return 125
		}
	}

	// The ids were resolved against the image and mapped into the namespace by
	// the parent; they have to be applied before the program starts, because
	// dropping privileges afterwards is no drop at all.
	//
	// A box that runs as root keeps the supplementary groups the caller had -
	// the user namespace inherits them and only a root host may clear them
	// (narwal-88t, measured 07.12.2026).
	// keep-id: the box's init keeps id 0 and the capabilities the mounts need;
	// the program is started below in a second user namespace, where the id it
	// was told to run as is what it sees. Mapping that id onto the caller in the
	// OUTER namespace does not work: a mapping without id 0 loses the
	// capabilities at the re-exec and then nothing can mount (measured
	// 07.12.2026).
	ids := userIDs{UID: spec.UID, GID: spec.GID, Groups: spec.Groups}
	if ids.isRoot() || spec.Userns == "keep-id" {
		// keep-id does not apply the ids here at all: the box's init is root and
		// needs the capabilities for the mounts, the program gets the id one
		// namespace deeper (keepIDAttr). Calling setgid(1212) here fails with
		// EINVAL, because the outer mapping does not contain it (measured
		// 07.12.2026).
		if err := clearSupplementaryGroups(); err != nil {
			fmt.Fprintf(stderr, "narwal: init: %v\n", err)
			markExited(exitFile, 125)
			return 125
		}
	} else {
		if err := applyUser(ids); err != nil {
			fmt.Fprintf(stderr, "narwal: init: %v\n", err)
			markExited(exitFile, 125)
			return 125
		}
	}

	// A terminal for the program, opened here and not on the host: /dev/pts in
	// a box is its own devpts instance, so a pty from outside is a node the box
	// cannot see - the program gets "not a tty" from ttyname and finds no
	// /dev/pts/<n> (measured 10.12.2026). The master stays with this init, which
	// relays it to the pipes the host handed us; fd 3 carries the resizes.
	var ttyMaster, ttySlave *os.File
	var consoleLn net.Listener
	if spec.Tty {
		master, slavePath, err := openPTY()
		if err != nil {
			fmt.Fprintf(stderr, "narwal: init: no terminal: %v\n", err)
			markExited(exitFile, 125)
			return 125
		}
		slave, err := os.OpenFile(slavePath, os.O_RDWR|syscall.O_NOCTTY, 0)
		if err != nil {
			master.Close()
			fmt.Fprintf(stderr, "narwal: init: %v\n", err)
			markExited(exitFile, 125)
			return 125
		}
		ttyMaster, ttySlave = master, slave
	}

	// A box that keeps its stdin open without a terminal gets a pipe: the program
	// reads it, this init writes into it whatever a client sends over the socket
	// (dockers -i, and kerns broker does the same with its pipe). Output needs
	// nothing here - it is the log, and attach reads it there.
	var stdinR, stdinW *os.File
	if !spec.Tty && spec.Stdin {
		r, w, err := os.Pipe()
		if err != nil {
			fmt.Fprintf(stderr, "narwal: init: no stdin pipe: %v\n", err)
			markExited(exitFile, 125)
			return 125
		}
		stdinR, stdinW = r, w
		defer stdinW.Close()
	}

	// Detached: there is no terminal on this side, so the terminal (or the pipe)
	// is offered on the socket the host handed us as fd 3. A box whose own stdin
	// is a terminal keeps the simpler path - its caller is the reader.
	if (spec.Tty || spec.Stdin) && !isTerminal(os.Stdin) {
		f := os.NewFile(3, "console")
		ln, err := consoleListener(f)
		f.Close()
		if err != nil {
			fmt.Fprintf(stderr, "narwal: init: no console socket: %v\n", err)
			markExited(exitFile, 125)
			return 125
		}
		consoleLn = ln
	}

	child := exec.Command(spec.Argv[0], spec.Argv[1:]...)
	child.Env = spec.Env
	child.Dir = spec.Cwd
	child.Stdin, child.Stdout, child.Stderr = os.Stdin, os.Stdout, os.Stderr
	if ttySlave != nil {
		// One stream, as docker's -t makes it.
		child.Stdin, child.Stdout, child.Stderr = ttySlave, ttySlave, ttySlave
	}
	if stdinR != nil {
		child.Stdin = stdinR
	}
	// A terminal needs a session leader that owns it, or /dev/tty stays ENXIO
	// and Ctrl-C never reaches the program. The spec asks for it, the box's own
	// stdin decides it: a box that was started without a terminal must not
	// claim one.
	attr := &syscall.SysProcAttr{}
	if spec.Userns == "keep-id" && !ids.isRoot() {
		// The program runs as its own id, the box around it as root: two
		// namespaces, one host id.
		attr = keepIDAttr(ids)
	}
	if ttySlave != nil {
		attr.Setsid, attr.Setctty, attr.Ctty = true, true, 0
		child.SysProcAttr = attr
	} else {
		// Its own process group, so a stop can signal the whole tree.
		attr.Setpgid = true
		child.SysProcAttr = attr
	}
	if err := child.Start(); err != nil {
		fmt.Fprintf(stderr, "narwal: %v\n", err)
		markExited(exitFile, 127)
		return 127
	}

	programStarted.Store(true)
	if stdinR != nil {
		// The program owns the read end now; what a client sends goes into the
		// write end, which this init keeps for as long as the box lives.
		stdinR.Close()
		if consoleLn != nil {
			go consoleInputOnly(consoleLn, stdinW)
		}
	}
	if ttySlave != nil {
		// The program owns the slave now. The master is relayed to the pipes
		// the host gave us; the deferred close drains what the box still wrote
		// before this init exits.
		ttySlave.Close()
		stop := make(chan struct{})
		relayEnd := make(chan struct{})
		go func() {
			if consoleLn != nil {
				// Nobody is there yet; the log is, and the client comes later.
				ttyRelayConsole(ttyMaster, os.Stdout, consoleLn, stop)
			} else {
				ttyRelay(ttyMaster, os.Stdin, os.Stdout, os.NewFile(3, "tty-control"), stop)
			}
			close(relayEnd)
		}()
		defer func() {
			close(stop)
			<-relayEnd
		}()
	}
	// The periodic health check runs as a goroutine of this init: it lives
	// exactly as long as the box, needs no daemon and no timer, and it is
	// already inside every namespace the probe needs.
	if healthFD >= 0 {
		go runHealthLoop(healthFD, time.Now(), spec)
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

	for _, d := range []string{"proc", "sys", "dev", "tmp", "run"} {
		if err := ensureDir(newroot, d, 0o755); err != nil {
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
			// A user namespace usually has no CAP_MKNOD, so the node cannot be
			// created; measured 04.12.2026: the box had no /dev/null at all and a
			// shell could not start a background command. The host's own device
			// file is bound instead, which needs no capability.
			if f, ferr := os.OpenFile(p, os.O_CREATE|os.O_WRONLY, 0o644); ferr == nil {
				f.Close()
				if berr := bindFile(filepath.Join("/dev", n.name), p, false); berr != nil {
					fmt.Fprintf(os.Stderr, "narwal: /dev/%s not mounted: %v\n", n.name, berr)
				}
			}
		}
	}
	// /dev/pts comes after the tmpfs on /dev, not before: the tmpfs covers
	// whatever was there, so a directory created earlier is gone and the mount
	// below had no target at all - the box had no /dev/pts, and a program with
	// -t got "not a tty" (measured 10.12.2026). Without this mount the box
	// cannot open a terminal of its own, and tmux or ssh inside a box have
	// nowhere to go.
	ptsDir := filepath.Join(newroot, "dev", "pts")
	if err := os.MkdirAll(ptsDir, 0o755); err != nil {
		return fmt.Errorf("mkdir /dev/pts: %w", err)
	}
	if err := unix.Mount("devpts", ptsDir, "devpts", unix.MS_NOSUID|unix.MS_NOEXEC, "newinstance,ptmxmode=0666,mode=0620"); err != nil {
		fmt.Fprintf(os.Stderr, "narwal: /dev/pts not mounted: %v\n", err)
	}
	os.Symlink("pts/ptmx", filepath.Join(newroot, "dev", "ptmx"))
	// /dev/shm is a tmpfs on every normal system and an image carries the
	// directory; a bare --rootfs carries nothing, and chrome stops with
	// "incorrect permissions on /dev/shm" (measured 09.12.2026). The size is
	// the kernel default; a box that needs more passes -v or mounts its own.
	shmDir := filepath.Join(newroot, "dev", "shm")
	if err := os.MkdirAll(shmDir, 0o1777); err != nil {
		return fmt.Errorf("mkdir /dev/shm: %w", err)
	}
	if err := unix.Mount("tmpfs", shmDir, "tmpfs", unix.MS_NOSUID|unix.MS_NODEV, "mode=1777"); err != nil {
		fmt.Fprintf(os.Stderr, "narwal: /dev/shm not mounted: %v\n", err)
	}
	for _, link := range [][2]string{{"fd", "/proc/self/fd"}, {"stdin", "/proc/self/fd/0"},
		{"stdout", "/proc/self/fd/1"}, {"stderr", "/proc/self/fd/2"}} {
		os.Symlink(link[1], filepath.Join(newroot, "dev", link[0]))
	}

	// Bind mounts and the host's resolver, resolved while the host paths still
	// exist: after the pivot there is no way back.
	if spec.Net == "boxnet" {
		src := filepath.Join(spec.BoxDir, hostsFileName)
		dst := filepath.Join(newroot, "etc", "hosts")
		if err := ensureFile(newroot, "etc/hosts"); err != nil {
			return err
		}
		if err := bindFile(src, dst, false); err != nil {
			fmt.Fprintf(os.Stderr, "narwal: /etc/hosts not mounted: %v\n", err)
		}
	}
	for _, m := range spec.Mounts {
		if err := bindInto(newroot, m); err != nil {
			return err
		}
	}
	if spec.Net == "host" || spec.Net == "boxnet" || spec.Net == "pasta" {
		// pasta's resolver comes from the box directory: the image's own
		// resolv.conf must stay untouched, it is shared by every box.
		src := ""
		if spec.Net == "pasta" {
			src = filepath.Join(spec.BoxDir, "resolv.conf")
		} else if p, err := filepath.EvalSymlinks("/etc/resolv.conf"); err == nil {
			src = p
		}
		if src != "" {
			dst := filepath.Join(newroot, "etc", "resolv.conf")
			if err := ensureFile(newroot, "etc/resolv.conf"); err != nil {
				return err
			}
			if err := bindFile(src, dst, true); err != nil {
				fmt.Fprintf(os.Stderr, "narwal: resolv.conf not mounted: %v\n", err)
			}
		}
	}
	if spec.Net != "host" && spec.Net != "boxnet" {
		if err := loopbackUp(); err != nil {
			fmt.Fprintf(os.Stderr, "narwal: loopback not raised: %v\n", err)
		}
	}
	if err := unix.Sethostname([]byte(spec.Hostname)); err != nil {
		return fmt.Errorf("set hostname %q: %w", spec.Hostname, err)
	}
	if err := os.Chdir(newroot); err != nil {
		return err
	}
	old := filepath.Join(newroot, ".old-root")
	if err := ensureDir(newroot, ".old-root", 0o700); err != nil {
		return err
	}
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

// boxHostname makes a name the box's kernel takes: 63 bytes at most, and only
// characters a hostname carries. Docker gives a container its id's first twelve
// characters; a box keeps its name as long as the name fits. testcontainers
// names its reaper "reaper_<64 hex>", and that name as hostname was EINVAL, the
// box died in its init with exit 125 (measured 08.12.2026).
func boxHostname(name string) string {
	var b strings.Builder
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9',
			r == '-', r == '.', r == '_':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	out := strings.Trim(b.String(), "-.")
	if len(out) > 63 {
		out = strings.Trim(out[:63], "-.")
	}
	if out == "" {
		return "narwal"
	}
	return out
}

// resolveInRoot maps a name onto the box's tree and follows symlinks the way
// the box will see them: an absolute target is read as rooted in root, never in
// the host's /. The string check in pathInside cannot see that, and an image
// whose /var/run points at /run made narwal create a file in the host's /run
// and bind there (measured 08.12.2026 with testcontainers' ryuk image, whose
// /var/run is an absolute symlink).
func resolveInRoot(root, rel string) (string, error) {
	cur := root
	pending := strings.Split(strings.TrimPrefix(path.Clean("/"+strings.TrimPrefix(rel, "/")), "/"), "/")
	if len(pending) == 1 && pending[0] == "" {
		return cur, nil
	}
	for hops := 0; len(pending) > 0; {
		part := pending[0]
		pending = pending[1:]
		switch part {
		case "", ".":
			continue
		case "..":
			// Climbing above the box is an escape: refuse it here rather than
			// letting the mount land somewhere the image chose.
			if cur == filepath.Clean(root) {
				return "", fmt.Errorf("%q climbs above %s", rel, root)
			}
			cur = filepath.Dir(cur)
			continue
		}
		next := filepath.Join(cur, part)
		fi, err := os.Lstat(next)
		if err != nil {
			// Nothing there yet, and a path that does not exist cannot be a
			// symlink: the rest can only go where the string says.
			return filepath.Join(append([]string{next}, pending...)...), nil
		}
		if fi.Mode()&os.ModeSymlink == 0 {
			cur = next
			continue
		}
		hops++
		if hops > 40 {
			return "", fmt.Errorf("%q: more than 40 symlinks on the way", rel)
		}
		target, err := os.Readlink(next)
		if err != nil {
			return "", err
		}
		if path.IsAbs(target) {
			cur = filepath.Clean(root)
		}
		pending = append(strings.Split(path.Clean(target), "/"), pending...)
	}
	return cur, nil
}

// pathInside maps a name from outside - a Dockerfile destination, a WORKDIR, a
// mount target - onto the tree and refuses it if a symlink on the way carries
// it out of that tree.
func pathInside(root, rel string) (string, error) {
	full := filepath.Join(root, filepath.FromSlash(strings.TrimPrefix(rel, "/")))
	if !insideRoot(root, full) {
		return "", fmt.Errorf("%q leaves the root %s", rel, root)
	}
	return full, nil
}

// ensureDir makes a directory inside root, never through a symlink that leaves it.
func ensureDir(root, rel string, mode os.FileMode) error {
	full, err := pathInside(root, rel)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(full, mode); err != nil {
		return err
	}
	return nil
}

// ensureFile creates an empty file that a bind mount can land on. An image is
// allowed to ship "etc/hosts" as a symlink; writing through it would write to
// the host, because before the pivot the link still resolves there.
func ensureFile(root, rel string) error {
	full, err := pathInside(root, rel)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		return err
	}
	if fi, err := os.Lstat(full); err == nil && fi.Mode()&os.ModeSymlink != 0 {
		if err := os.Remove(full); err != nil {
			return err
		}
	}
	f, err := os.OpenFile(full, os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	return f.Close()
}

func bindInto(newroot string, m mountSpec) error {
	// The target goes through the same resolution as everything else in the
	// tree: an absolute symlink in the image must not carry the mount out of
	// the box (measured 08.12.2026: /var/run -> /run created /run/docker.sock
	// on the host and bound there).
	dst, err := resolveInRoot(newroot, m.Dst)
	if err != nil {
		return fmt.Errorf("bind %s: %v", m.Dst, err)
	}
	if !insideRoot(newroot, dst) {
		return fmt.Errorf("bind %s: leaves the box %s", m.Dst, newroot)
	}
	info, err := os.Stat(m.Src)
	if err != nil {
		return fmt.Errorf("bind %s: %v", m.Src, err)
	}
	if info.IsDir() {
		if err := os.MkdirAll(dst, 0o755); err != nil {
			return err
		}
		if err := unix.Mount(m.Src, dst, "", unix.MS_BIND|unix.MS_REC, ""); err != nil {
			return err
		}
		if m.ReadOnly {
			return remountReadOnly(dst)
		}
		return nil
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

// remountReadOnly turns a finished bind mount into a read-only one. The
// recursive remount keeps the flag on submounts; kernels before 5.12 refuse it,
// so the plain remount is the fallback.
func remountReadOnly(dst string) error {
	err := unix.Mount("", dst, "", unix.MS_BIND|unix.MS_REMOUNT|unix.MS_RDONLY|unix.MS_REC, "")
	if err == nil {
		return nil
	}
	if err := unix.Mount("", dst, "", unix.MS_BIND|unix.MS_REMOUNT|unix.MS_RDONLY, ""); err != nil {
		return fmt.Errorf("remount %s read-only: %w", dst, err)
	}
	return nil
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
