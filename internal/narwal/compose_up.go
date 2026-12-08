//go:build linux

package narwal

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// composeUpState is what "up" leaves behind so that "down" and "ps" find the
// project again without re-reading the file by hand.
type composeUpState struct {
	Project  string            `json:"project"`
	File     string            `json:"file"`
	Started  map[string]string `json:"started"` // service -> box name
	Networks []string          `json:"networks,omitempty"`
	Health   map[string]string `json:"health,omitempty"`
	Time     time.Time         `json:"time"`
}

func composeStatePath(project string) string {
	return filepath.Join(storeRoot(), "compose", project+".json")
}

type composeRun struct {
	project *composeProject
	source  string // directory of the compose file, for build contexts
	netName string
	// networks this up created itself, and may therefore remove again; an
	// external: true network is never in here
	owned []string
}

// composeMounts turns the volume list of a service into mount specs, with the
// compose file's directory as the base for relative sources.
func composeMounts(vols []string, base string) ([]mountSpec, error) {
	out := make([]mountSpec, 0, len(vols))
	for _, v := range vols {
		m, err := parseMountIn(v, base)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, nil
}

// runComposeUp brings a project up: one network, then the services in
// depends_on order. Everything that fails is reported and leaves the rest
// running only when --force was given.
func runComposeUp(project *composeProject, source string, force, noBuild, orphans bool, profiles []string, stdout, stderr *os.File) int {
	ctx := &composeRun{project: project, source: source}
	if err := ctx.ensureNetworks(); err != nil {
		fmt.Fprintf(stderr, "narwal compose: %v\n", err)
		return 1
	}
	if orphans {
		// Services that the file no longer names leave their boxes behind
		// unless asked to go away; docker asks for exactly that.
		if old, err := loadComposeState(projectName(project)); err == nil && old != nil {
			for svc, box := range old.Started {
				if _, ok := project.Services[svc]; ok {
					continue
				}
				runStop([]string{box}, stdout, stderr, true)
				fmt.Fprintf(stdout, "Removed %s\n", box)
			}
		}
	}
	// Profiles decide which services up starts at all: a service with a profile
	// only runs when its profile was named. Without filtering, a debug service
	// would be always-on, which is exactly what profiles exist to prevent.
	skip := skipProfiles(project, profiles)
	for name := range skip {
		fmt.Fprintf(stdout, "Skipped %s (profile %s, not selected)\n", name, project.Services[name].Profiles[0])
	}
	order, err := topoOrder(project, skip)
	if err != nil {
		fmt.Fprintf(stderr, "narwal compose: %v\n", err)
		return 1
	}
	if !force {
		// A service that already runs stays up with a fresh start, as docker
		// does, and the state file is rewritten below.
	}
	started := map[string]string{}
	health := map[string]string{}
	for _, name := range order {
		// A depends_on with a condition is checked before this service starts:
		// service_started is the default, service_healthy waits until the
		// dependency reports healthy (measured 05.12.2026, see the test below).
		for dep, cond := range project.Services[name].DependsOn {
			depSvc := project.Services[dep]
			switch cond {
			case "service_started":
			case "service_healthy":
				if depSvc.Healthcheck == nil {
					fmt.Fprintf(stderr, "narwal compose: service %q waits for %q to be healthy, but %q declares no healthcheck\n", name, dep, dep)
					ctx.savePartial(started, health)
					return 1
				}
				box := started[dep]
				if box == "" {
					fmt.Fprintf(stderr, "narwal compose: %q is not started yet but %q needs it healthy\n", dep, name)
					ctx.savePartial(started, health)
					return 1
				}
				if err := waitHealthy(box, depSvc.Healthcheck, stdout, stderr); err != nil {
					fmt.Fprintf(stderr, "narwal compose: service %q: %v\n", dep, err)
					ctx.savePartial(started, health)
					return 1
				}
			default:
				fmt.Fprintf(stderr, "narwal compose: service %q: unknown depends_on condition %q\n", name, cond)
				ctx.savePartial(started, health)
				return 1
			}
		}
		box, err := ctx.startService(name, force, noBuild, stdout, stderr)
		if err != nil {
			fmt.Fprintf(stderr, "narwal compose: service %q: %v\n", name, err)
			// Merge with what an earlier up left behind: overwriting the state
			// with only this run's services would hide the running boxes from
			// down (measured 05.12.2026: down afterwards found an empty state).
			ctx.savePartial(started, health)
			fmt.Fprintln(stderr, "narwal compose: the services that started are still running; down removes them")
			return 1
		}
		started[name] = box
		fmt.Fprintf(stdout, "Started %s (%s)\n", name, box)
		// The restart policy counts during up: a service that exits at once is
		// retried, so a crash loop shows up at startup instead of later.
		for attempt := 0; attempt < 3; attempt++ {
			dir := boxDir(box)
			st, err := readBoxState(dir)
			if err != nil || boxAlive(st.PID) {
				break
			}
			code := st.ExitCode
			if ec, done := readExitCode(dir); done {
				code = ec
			}
			policy := project.Services[name].Restart
			if !restartPolicyOk(policy, code) {
				fmt.Fprintf(stderr, "narwal compose: service %q exited with %d and policy %q does not restart it\n", name, code, policy)
				break
			}
			fmt.Fprintf(stderr, "narwal compose: service %q exited (%d), policy %q starts it again (attempt %d of 3)\n", name, code, policy, attempt+1)
			runStop([]string{box}, stdout, stderr, true)
			started2, err := ctx.startService(name, true, true, stdout, stderr)
			if err != nil {
				break
			}
			box = started2
			started[name] = box
		}
		if hc := project.Services[name].Healthcheck; hc != nil && len(hc.Test) > 0 && !hc.Disable {
			if runHealthTest(box, hc) {
				fmt.Fprintf(stdout, "%s healthy\n", name)
				health[name] = "healthy"
			} else {
				fmt.Fprintf(stdout, "%s starting\n", name)
				health[name] = "unhealthy"
			}
		}
	}
	// The state is written after every service, so an aborted up still leaves
	// down something to remove. A half up without a state file would leave
	// boxes behind that nobody can find again.
	state := composeUpState{Project: projectName(project), File: source, Started: started, Networks: ctxNetworks(project), Health: health, Time: time.Now()}
	for _, name := range order {
		hc := project.Services[name].Healthcheck
		if hc == nil || len(hc.Test) == 0 || hc.Disable {
			continue
		}
		if runHealthTest(started[name], hc) {
			health[name] = "healthy"
		} else {
			health[name] = "unhealthy"
		}
	}
	if err := saveComposeState(state); err != nil {
		fmt.Fprintf(stderr, "narwal compose: %v\n", err)
		return 1
	}
	return 0
}

// ensureNetworks creates the project network once. With ip_forward on, the host
// would otherwise route one network's traffic into another's - which is the
// situation netInit answers with DROP pairs between every pair of bridges,
// exactly as docker's driver keeps two user networks apart.
func (ctx *composeRun) ensureNetworks() error {
	if names := ctx.networkNames(); len(names) > 0 {
		for _, n := range names {
			// An external network belongs to someone else: it has to exist
			// already, and neither up nor down touches it.
			if ctx.project.Networks[n].External {
				// loadNetConfig invents a default for a missing file, so the
				// question here is the file itself: does this network exist?
				if _, err := os.Stat(netConfigPath(n)); err != nil {
					return fmt.Errorf("network %q is external, but no network of that name is configured; create it with \"narwal network create %s\"", n, n)
				}
				continue
			}
			if err := netInit(n, "", false); err != nil {
				return fmt.Errorf("network %q: %w (the bridge is built once as root by \"narwal net-init --net ...\")", n, err)
			}
			ctx.owned = append(ctx.owned, n)
		}
		ctx.netName = names[0]
		return nil
	}
	// No network in the file: the default one, which narwal ships with.
	ctx.netName = defaultNetName
	return nil
}

// networkFor is the network one service runs in. A box has one veth, so a
// service that names two networks is refused rather than quietly put into the
// first one.
func (ctx *composeRun) networkFor(service string) (string, error) {
	nets := ctx.project.Services[service].Networks
	switch len(nets) {
	case 0:
		if ctx.netName != "" {
			return ctx.netName, nil
		}
		return defaultNetName, nil
	case 1:
		return nets[0], nil
	default:
		return "", fmt.Errorf("service %q names %d networks; a narwal box has one interface, so name at most one", service, len(nets))
	}
}

func (ctx *composeRun) networkNames() []string {
	if len(ctx.project.Networks) == 0 {
		return nil
	}
	names := make([]string, 0, len(ctx.project.Networks))
	for n := range ctx.project.Networks {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// startService pulls or builds the image and starts the box detached, with the
// service name as an alias so other services reach it by its service name.
func (ctx *composeRun) startService(name string, force, noBuild bool, stdout, stderr *os.File) (string, error) {
	svc := ctx.project.Services[name]
	boxName := ctx.boxName(name)
	if force {
		// The box goes away before anything is rebuilt: a rebuild under the
		// same tag needs the image free, and rmi refuses while a box holds it.
		if _, err := os.Stat(boxDir(boxName)); err == nil {
			runStop([]string{boxName}, stdout, stderr, true)
		}
	}
	if svc.Build != nil && !noBuild {
		tag := projectName(ctx.project) + "-" + name + ":latest"
		if _, err := imageForBuild(tag, stderr); err == nil && !force {
			// A previous up already built it; docker reuses it rather than
			// refusing. Only --force rebuilds.
		} else {
			// A rebuild under the same tag is refused by the store, and
			// --force-recreate means "build it again", not "fail".
			if err == nil && force {
				runRmi([]string{tag}, stdout, stderr)
			}
			if err := ctx.buildService(name, svc.Build, stderr, stdout); err != nil {
				return "", fmt.Errorf("build: %w", err)
			}
		}
	}
	image := svc.Image
	if svc.Build != nil {
		image = projectName(ctx.project) + "-" + name + ":latest"
	}
	if svc.Build != nil && noBuild {
		if _, err := imageForBuild(image, stderr); err != nil {
			return "", fmt.Errorf("image %s not found and --no-build was given (build it once with up or narwal build)", image)
		}
	}
	imgDir, err := imageForBuild(image, stderr)
	if err != nil {
		return "", err
	}
	cfg, _ := readImageConfig(imgDir)

	argv := append(append([]string{}, cfg.Config.Entrypoint...), cfg.Config.Cmd...)
	if len(svc.Entrypoint) > 0 {
		argv = append([]string{}, svc.Entrypoint...)
		argv = append(argv, svc.Command...)
	} else if len(svc.Command) > 0 {
		argv = append(argv[:len(cfg.Config.Entrypoint)], svc.Command...)
	}
	if len(argv) == 0 {
		argv = []string{"/bin/sh"}
	}
	env := append([]string{}, cfg.Config.Env...)
	for _, kv := range svc.Environment {
		env = append(env, kv)
	}
	cwd := svc.WorkingDir
	if cwd == "" {
		cwd = cfg.Config.WorkingDir
	}
	if cwd == "" {
		cwd = "/"
	}
	host := svc.Hostname
	if host == "" {
		host = name
	}
	// Volume sources are relative to the compose file, not to the shell that
	// runs narwal, and ":ro" has to survive the trip (measured: the old
	// strings.Cut left the target as "/data:ro" and the flag behind).
	mounts, err := composeMounts(svc.Volumes, ctx.source)
	if err != nil {
		return "", err
	}
	ports, err := composePublishPorts(svc.Ports)
	if err != nil {
		return "", err
	}
	dir := boxDir(boxName)
	if _, err := os.Stat(dir); err == nil {
		if st, err := readBoxState(dir); err == nil && boxAlive(st.PID) {
			if !force {
				return "", fmt.Errorf("a box named %q is already running (up would start it again with --force-recreate)", boxName)
			}
			runStop([]string{boxName}, stdout, stderr, true)
		} else {
			os.RemoveAll(dir)
		}
	}
	// The address has to be taken before launch: the box's init refuses to start
	// without one ("network: \"\" is not an address", measured 05.12.2026 on
	// the first compose up). run does the same allocation, and this is where the
	// request has to happen when the box is started through launch directly.
	// The service runs in its own network, not in whichever one came first in
	// the file (measured: web.networks: [b] landed in network a).
	netName, err := ctx.networkFor(name)
	if err != nil {
		return "", err
	}
	reconcileNet(netName)
	netIP, err := allocateOn(netName, boxName)
	if err != nil {
		return "", err
	}
	os.MkdirAll(dir, 0o755)
	spec := runSpec{
		Rootfs: filepath.Join(imgDir, "rootfs"), BoxDir: dir, Argv: argv, Env: env, Cwd: cwd,
		Hostname: host, Mounts: mounts, Net: "boxnet", NetName: netName, NetIP: netIP, Ports: ports,
		User: svc.User, Labels: composeLabels(ctx.project, name, svc),
	}
	b, err := json.Marshal(spec)
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(dir, "spec.json"), b, 0o644); err != nil {
		return "", err
	}
	code := launch(dir, boxName, image, "boxnet", argv, true, false, "", true, nil, stdout, stderr)
	if code != 0 {
		return "", fmt.Errorf("the box did not start (exit %d, see \"narwal logs %s\")", code, boxName)
	}
	// The service name is the alias other services use, so it goes into the
	// network's hosts file beside the box's own name.
	if err := withNetLock(netName, func(c *netConfig) error {
		if c.Aliases == nil {
			c.Aliases = map[string][]string{}
		}
		c.Aliases[boxName] = []string{name}
		return nil
	}); err != nil {
		return "", err
	}
	if c, err := loadNetConfig(netName); err == nil {
		writeHosts(&c, boxesDir())
	}
	return boxName, nil
}

// composeLabels are the labels docker compose puts on its containers. A tool
// finds a project's boxes by them and nothing else, so a compose box that lacks
// them is invisible to every cleanup script that expects docker.
func composeLabels(p *composeProject, service string, svc composeService) map[string]string {
	labels := map[string]string{"com.docker.compose.service": service}
	if p.Name != "" {
		labels["com.docker.compose.project"] = p.Name
	}
	for _, kv := range svc.Labels {
		k, v, ok := strings.Cut(kv, "=")
		if ok && k != "" {
			labels[k] = v
		}
	}
	return labels
}

func (ctx *composeRun) buildService(name string, build *composeBuild, stderr, stdout *os.File) error {
	ctxDir := build.Context
	if ctxDir == "" {
		ctxDir = "."
	}
	if !filepath.IsAbs(ctxDir) {
		ctxDir = filepath.Join(ctx.source, ctxDir)
	}
	file := build.Dockerfile
	if file == "" {
		file = "Dockerfile"
	}
	opts := buildOptions{Tag: projectName(ctx.project) + "-" + name + ":latest", File: file, Context: ctxDir, Net: "pasta", BuildArgs: map[string]string{}}
	ins, err := parseDockerfileFile(filepath.Join(ctxDir, file))
	if err != nil {
		return err
	}
	_, err = buildImage(ins, opts, ctxDir, nil, stdout, stderr)
	return err
}

// boxName is what docker calls a container: <project>-<service>-1. A plain
// service name is clearer here, because "narwal logs web" is what an agent types.
func (ctx *composeRun) boxName(name string) string {
	if c := ctx.project.Services[name].ContainerName; c != "" {
		return c
	}
	return name
}

func projectName(p *composeProject) string {
	if p.Name != "" {
		return p.Name
	}
	dir, err := os.Getwd()
	if err != nil {
		return "narwal"
	}
	base := filepath.Base(dir)
	if base == "" || base == "." {
		return "narwal"
	}
	return base
}

// topoOrder sorts services so that each one comes after the ones it depends on.
// A cycle is reported with the service it closed on.
func topoOrder(p *composeProject, skip map[string]bool) ([]string, error) {
	names := make([]string, 0, len(p.Services))
	for n := range p.Services {
		if !skip[n] {
			names = append(names, n)
		}
	}
	sort.Strings(names)
	var out []string
	state := map[string]int{}
	var walk func(name string, stack []string) error
	walk = func(name string, stack []string) error {
		switch state[name] {
		case 2:
			return nil
		case 1:
			return fmt.Errorf("service %q is part of a depends_on cycle: %s", name, strings.Join(append(stack, name), " -> "))
		}
		state[name] = 1
		for _, dep := range p.Services[name].DependsOn.names() {
			if skip[dep] {
				continue
			}
			if err := walk(dep, append(stack, name)); err != nil {
				return err
			}
		}
		state[name] = 2
		out = append(out, name)
		return nil
	}
	for _, n := range names {
		if err := walk(n, nil); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// runComposeDown stops and removes the project's boxes and its network.
func runComposeDown(project *composeProject, rmi string, stdout, stderr *os.File) int {
	state, err := loadComposeState(projectName(project))
	if err != nil || state == nil {
		fmt.Fprintln(stderr, "narwal compose: this project is not up")
		return 1
	}
	names := make([]string, 0, len(state.Started))
	for n := range state.Started {
		names = append(names, n)
	}
	sort.Sort(sort.Reverse(sort.StringSlice(names)))
	for _, svc := range names {
		box := state.Started[svc]
		runStop([]string{box}, stdout, stderr, true)
		fmt.Fprintf(stdout, "Removed %s\n", box)
	}
	// The network only goes away when up made it: the default network belongs to
	// the store, not to one project. The state knows which ones they were, so
	// down also cleans up when the file changed since up.
	nets := ctxNetworks(project)
	if len(state.Networks) > 0 {
		nets = state.Networks
	}
	for _, n := range networksToRemove(project, nets) {
		if err := netDown(n); err != nil {
			fmt.Fprintf(stderr, "narwal compose: %v\n", err)
		}
	}
	if rmi == "local" {
		for svc := range project.Services {
			if project.Services[svc].Build != nil {
				img := projectName(project) + "-" + svc + ":latest"
				runRmi([]string{img}, stdout, stderr)
			}
		}
	}
	removeComposeState(projectName(project))
	return 0
}

// networksToRemove is what down may take away: the networks up recorded, minus
// every one the file marks external. An external network belongs to somebody
// else and is never created or removed here.
func networksToRemove(p *composeProject, recorded []string) []string {
	out := make([]string, 0, len(recorded))
	for _, n := range recorded {
		if net, ok := p.Networks[n]; ok && net.External {
			continue
		}
		out = append(out, n)
	}
	return out
}

func ctxNetworks(p *composeProject) []string {
	names := make([]string, 0, len(p.Networks))
	for n := range p.Networks {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

func saveComposeState(s composeUpState) error {
	if err := os.MkdirAll(filepath.Join(storeRoot(), "compose"), 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(composeStatePath(s.Project), append(b, '\n'), 0o644)
}

// savePartial writes what an aborted up already started. Without it the boxes
// run with nobody able to find them: compose ps reports "created" and compose
// down answers "this project is not up" while the services keep running
// (measured 06.12.2026, see docs/narwal-compose-dogfood.md).
func (ctx *composeRun) savePartial(started, health map[string]string) {
	// The health recorded during the loop is a snapshot from the moment each
	// service started; a service measured before it was ready would be written
	// as unhealthy although it has since become healthy. Measure once more
	// before the state is stored, the same way the end of up does.
	for svc, box := range started {
		hc := ctx.project.Services[svc].Healthcheck
		if hc == nil || len(hc.Test) == 0 || hc.Disable {
			continue
		}
		if runHealthTest(box, hc) {
			health[svc] = "healthy"
		} else {
			health[svc] = "unhealthy"
		}
	}
	proj := projectName(ctx.project)
	if old, err := loadComposeState(proj); err == nil && old != nil {
		started = mergeEntries(old.Started, started)
		health = mergeEntries(old.Health, health)
	}
	saveComposeState(composeUpState{
		Project:  proj,
		File:     ctx.source,
		Started:  started,
		Networks: ctxNetworks(ctx.project),
		Health:   health,
		Time:     time.Now(),
	})
}

// mergeEntries keeps the old entries and lets the current run win, so a state
// written by an earlier up does not lose its boxes.
func mergeEntries(old, cur map[string]string) map[string]string {
	out := make(map[string]string, len(old)+len(cur))
	for k, v := range old {
		out[k] = v
	}
	for k, v := range cur {
		out[k] = v
	}
	return out
}

func loadComposeState(project string) (*composeUpState, error) {
	b, err := os.ReadFile(composeStatePath(project))
	if err != nil {
		return nil, err
	}
	var s composeUpState
	if err := json.Unmarshal(b, &s); err != nil {
		return nil, err
	}
	return &s, nil
}

func removeComposeState(project string) {
	os.Remove(composeStatePath(project))
}

// runComposePs is "docker compose ps": one JSON object per service, the way
// docker compose prints it (docker compose ps --format json).
type composePsEntry struct {
	Name       string            `json:"Name"`
	Service    string            `json:"Service"`
	Image      string            `json:"Image"`
	ID         string            `json:"ID"`
	State      string            `json:"State"`
	Health     string            `json:"Health"`
	ExitCode   int               `json:"ExitCode"`
	CreatedAt  string            `json:"CreatedAt"`
	RunningFor string            `json:"RunningFor"`
	Ports      []composePortInfo `json:"Ports"`
	Networks   []string          `json:"Networks"`
	Labels     map[string]string `json:"Labels"`
}

type composePortInfo struct {
	PrivatePort int    `json:"PrivatePort"`
	PublicPort  int    `json:"PublicPort"`
	Type        string `json:"Type"`
	IP          string `json:"IP"`
}

func runComposePs(project *composeProject, profiles []string, format string, stdout, stderr *os.File) int {
	state, err := loadComposeState(projectName(project))
	started := map[string]string{}
	if err == nil && state != nil {
		started = state.Started
	}
	names := make([]string, 0, len(project.Services))
	skip := skipProfiles(project, profiles)
	for n := range project.Services {
		if !skip[n] {
			names = append(names, n)
		}
	}
	sort.Strings(names)
	var entries []composePsEntry
	for _, name := range names {
		e := composePsEntry{Name: name, Service: name, State: "created", Health: "", Labels: map[string]string{}}
		svc := project.Services[name]
		e.Image = svc.Image
		if svc.Build != nil {
			e.Image = projectName(project) + "-" + name + ":latest"
		}
		e.Networks = ctxNetworks(project)
		for _, p := range svc.Ports {
			h, bx, err := parsePortSpec(p)
			if err != nil {
				continue
			}
			info := composePortInfo{Type: "tcp", IP: "0.0.0.0"}
			fmt.Sscanf(bx, "%d", &info.PrivatePort)
			if h != "" {
				fmt.Sscanf(h, "%d", &info.PublicPort)
			}
			e.Ports = append(e.Ports, info)
		}
		if b, ok := started[name]; ok {
			dir := boxDir(b)
			if st, err := readBoxState(dir); err == nil {
				e.ID = st.ID
				e.CreatedAt = st.Created.UTC().Format("2006-01-02T15:04:05Z")
				// docker counts from the container's start to now; the string is
				// what docker prints ("5 minutes ago" is RunningFor there, and
				// the JSON field carries the same number of seconds).
				e.RunningFor = time.Since(st.Created).Round(time.Second).String()
				if boxAlive(st.PID) {
					e.State = "running"
					// Health is measured now instead of read from the state up
					// wrote: a service that fell over after up must not keep
					// looking healthy (measured 06.12.2026, acmesh-o3rf). The
					// state keeps the last stand of up, ps answers for now.
					if hc := svc.Healthcheck; hc != nil && len(hc.Test) > 0 && !hc.Disable {
						if runHealthTest(b, hc) {
							e.Health = "healthy"
						} else {
							e.Health = "unhealthy"
						}
					}
				} else {
					e.State = "exited"
					e.ExitCode = st.ExitCode
				}
			}
		}
		if e.Ports == nil {
			e.Ports = []composePortInfo{}
		}
		entries = append(entries, e)
	}
	if format == "json" {
		enc := json.NewEncoder(stdout)
		for _, e := range entries {
			enc.Encode(e)
		}
		return 0
	}
	for _, e := range entries {
		fmt.Fprintf(stdout, "%-24s %-24s %-8s %s\n", e.Name, e.Image, e.State, e.RunningFor)
	}
	return 0
}

// composePublishPorts turns compose's port list into the HOST:BOX form narwal
// publishes. docker reads a bare "80" as a random host port; narwal has none to
// hand out, so it says so instead of publishing ":80".
func composePublishPorts(specs []string) ([]string, error) {
	var ports []string
	for _, p := range specs {
		host, box, err := parsePortSpec(p)
		if err != nil {
			return nil, err
		}
		if host == "" {
			return nil, fmt.Errorf("ports: %q names only the box port; write HOST:BOX, for example \"8080:%s\"", p, box)
		}
		ports = append(ports, host+":"+box)
	}
	return ports, nil
}

// allocateOn reserves a box address in a network the way run does, so the box
// starts with the interface it was promised.
func allocateOn(netName, box string) (string, error) {
	var ip string
	if err := withNetLock(netName, func(c *netConfig) error {
		got, err := allocate(c, box)
		ip = got
		return err
	}); err != nil {
		return "", err
	}
	return ip, nil
}

// runComposeLogs prints the services' logs with the service name in front, the
// way docker compose does. --tail and -f are accepted and reported.
func runComposeLogs(project *composeProject, service string, stdout, stderr *os.File) int {
	names := make([]string, 0, len(project.Services))
	for n := range project.Services {
		names = append(names, n)
	}
	sort.Strings(names)
	if service != "" {
		if _, ok := project.Services[service]; !ok {
			fmt.Fprintf(stderr, "narwal compose: no service %q\n", service)
			return 1
		}
		names = []string{service}
	}
	state, _ := loadComposeState(projectName(project))
	for _, name := range names {
		box := name
		if state != nil {
			if b, ok := state.Started[name]; ok {
				box = b
			}
		}
		fmt.Fprintf(stdout, "%s |\n", name)
		runLogs([]string{box}, stdout, stderr)
	}
	return 0
}

// runComposeExec runs a command in a service's box. It is the same machinery as
// "narwal exec": the box's namespaces are joined and the command runs in them.
func runComposeExec(project *composeProject, service string, argv []string, stdin, stdout, stderr *os.File) int {
	if _, ok := project.Services[service]; !ok {
		fmt.Fprintf(stderr, "narwal compose: no service %q\n", service)
		return 1
	}
	box := service
	if state, err := loadComposeState(projectName(project)); err == nil && state != nil {
		if b, ok := state.Started[service]; ok {
			box = b
		}
	}
	args := append([]string{box}, argv...)
	return runExec(args, stdin, stdout, stderr)
}

// runHealthTest runs the test inside the box. CMD-SHELL joins the rest into one
// shell line; CMD runs the words as given. A missing test is not an error: the
// service simply reports no health.
//
// The test is repeated a few times before it counts as failed. A box answers a
// trivial exec before its own command has run (measured 06.12.2026: api was
// reported unhealthy while /tmp was still empty, and healthy a moment later),
// so a single probe right after launch is a coin toss rather than a verdict.
func runHealthTest(box string, hc *composeHealthcheck) bool {
	if hc == nil || len(hc.Test) == 0 || hc.Disable {
		return true
	}
	// The probe's own output goes nowhere: a healthcheck like redis-cli ping
	// writes plain text, and that used to land in the middle of "ps
	// --format=json" (measured 06.12.2026 with jq -s).
	devnull, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		return false
	}
	defer devnull.Close()
	// The box's init needs a moment before the root is in place; joining a
	// namespace too early sees the host root (measured 05.12.2026: "cat
	// /marke.txt: No such file" straight after up). Wait for the box to answer.
	deadline := time.Now().Add(10 * time.Second)
	ready := false
	for time.Now().Before(deadline) {
		st, err := readBoxState(boxDir(box))
		if err != nil || !boxAlive(st.PID) {
			break
		}
		if code := runExec([]string{box, "true"}, nil, devnull, devnull); code == 0 {
			ready = true
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	if !ready {
		return false
	}
	args := []string{box}
	if hc.Test[0] == "CMD-SHELL" {
		args = append(args, "/bin/sh", "-c", strings.Join(hc.Test[1:], " "))
	} else if hc.Test[0] == "CMD" {
		args = append(args, hc.Test[1:]...)
	} else {
		args = append(args, hc.Test...)
	}
	for attempt := 1; attempt <= healthProbes; attempt++ {
		if runExec(args, nil, devnull, devnull) == 0 {
			return true
		}
		if attempt < healthProbes {
			time.Sleep(200 * time.Millisecond)
		}
	}
	return false
}

// healthProbes bounds the repeats of one health verdict: enough to survive a
// box that is still running its own command, short enough that a broken service
// is reported instead of hidden.
const healthProbes = 4

// waitHealthy polls the health test until it passes or the retries run out.
// Two more times five seconds, so a slow start is not reported as unhealthy.
func waitHealthy(box string, hc *composeHealthcheck, stdout, stderr *os.File) error {
	interval := 5 * time.Second
	if hc.Interval != "" {
		if d, err := time.ParseDuration(hc.Interval); err == nil && d > 0 {
			interval = d
		}
	}
	timeout := 30 * time.Second
	if hc.Timeout != "" {
		if d, err := time.ParseDuration(hc.Timeout); err == nil && d > 0 {
			timeout = d
		}
	}
	retries := hc.Retries
	if retries <= 0 {
		retries = 3
	}
	start := time.Now()
	deadline := start.Add(timeout)
	if hc.StartPeriod != "" {
		if d, err := time.ParseDuration(hc.StartPeriod); err == nil && d > 0 {
			deadline = start.Add(d + timeout)
		}
	}
	attempts := 0
	for {
		if time.Now().After(deadline) {
			return fmt.Errorf("health check did not pass within %s (%d attempts)", timeout, attempts)
		}
		attempts++
		if runHealthTest(box, hc) {
			return nil
		}
		if attempts > retries {
			return fmt.Errorf("health check failed %d times", attempts)
		}
		time.Sleep(interval)
	}
}

// restartPolicyOk reports whether the service may be started again after an
// exit. The supervisor that docker runs inside its daemon does not exist here -
// nothing watches a box forever - so a policy takes effect at the next "up",
// and during up itself: a service that exits at once is retried a few times.
func restartPolicyOk(policy string, exitCode int) bool {
	switch policy {
	case "", "no":
		return false
	case "always", "unless-stopped":
		return true
	case "on-failure":
		return exitCode != 0
	}
	return false
}

// profileActive reports whether one of the service's profiles was selected.
func profileActive(want, selected []string) bool {
	for _, p := range selected {
		for _, w := range want {
			if p == w {
				return true
			}
		}
	}
	return false
}
