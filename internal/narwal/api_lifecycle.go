//go:build linux

package narwal

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// The lifecycle half of the Docker API: create, start, wait, kill, stop, rm and
// the event stream. Like the reading half it is an adapter - a box created here
// is a box directory with spec.json and status.json, started through the same
// launch() that "narwal run -d" uses. There is no second kind of box.

// apiCreateBody is the part of docker's create request narwal reads. Fields
// outside it are checked by apiRefuseCreate and answered with a reason instead
// of being dropped: an ignored Memory limit is a lie about the box.
type apiPortBinding struct {
	HostIP   string `json:"HostIp"`
	HostPort string `json:"HostPort"`
}

type apiHostConfig struct {
	Binds        []string `json:"Binds"`
	NetworkMode  string   `json:"NetworkMode"`
	Privileged   bool     `json:"Privileged"`
	Memory       int64    `json:"Memory"`
	NanoCpus     int64    `json:"NanoCpus"`
	Devices      []any    `json:"Devices"`
	CgroupParent string   `json:"CgroupParent"`
	PidMode      string   `json:"PidMode"`
	IpcMode      string   `json:"IpcMode"`
	CapAdd       []string `json:"CapAdd"`
	// PortBindings is docker's map from "80/tcp" to the host ports; narwal
	// forwards tcp the way its own -p does.
	PortBindings  map[string][]apiPortBinding `json:"PortBindings"`
	RestartPolicy struct {
		Name string `json:"Name"`
	} `json:"RestartPolicy"`
}

type apiCreateBody struct {
	Image      string            `json:"Image"`
	Cmd        []string          `json:"Cmd"`
	Entrypoint []string          `json:"Entrypoint"`
	Env        []string          `json:"Env"`
	WorkingDir string            `json:"WorkingDir"`
	User       string            `json:"User"`
	Hostname   string            `json:"Hostname"`
	Labels     map[string]string `json:"Labels"`
	Tty        bool              `json:"Tty"`
	HostConfig apiHostConfig     `json:"HostConfig"`
}

// serveCreate makes a box that is not running yet, the way docker create does.
func (s *apiServer) serveCreate(w http.ResponseWriter, r *http.Request) {
	var body apiCreateBody
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		apiError(w, http.StatusBadRequest, fmt.Sprintf("the create body is not readable: %v", err))
		return
	}
	if msg := apiRefuseCreate(body); msg != "" {
		apiError(w, http.StatusBadRequest, msg)
		return
	}
	name := r.URL.Query().Get("name")
	if name == "" {
		name = apiRandomName(body.Image)
	}
	if err := validName("box", name); err != nil {
		apiError(w, http.StatusBadRequest, err.Error())
		return
	}
	dir := boxDir(name)
	if dirExists(dir) {
		apiError(w, http.StatusConflict, fmt.Sprintf("Conflict: a box named %q exists already", name))
		return
	}
	imageRef, err := parseRef(body.Image)
	if err != nil {
		apiError(w, http.StatusBadRequest, fmt.Sprintf("No such image: %s", body.Image))
		return
	}
	imgDir := imageDirResolved(imageRef.key())
	cfg, err := readImageConfig(imgDir)
	if err != nil {
		apiError(w, http.StatusNotFound, fmt.Sprintf("No such image: %s (pull it with POST /images/create)", body.Image))
		return
	}
	argv := apiArgv(body, cfg)
	if len(argv) == 0 {
		apiError(w, http.StatusBadRequest, "the image has no CMD and the request names none: there is nothing to run")
		return
	}
	cwd := body.WorkingDir
	if cwd == "" {
		cwd = cfg.Config.WorkingDir
	}
	if cwd == "" {
		cwd = "/"
	}
	user := body.User
	if user == "" {
		user = cfg.Config.User
	}
	host := boxHostname(body.Hostname)
	if body.Hostname == "" {
		host = boxHostname(name)
	}
	mounts := make([]mountSpec, 0, len(body.HostConfig.Binds))
	for _, b := range body.HostConfig.Binds {
		m, err := parseMount(b)
		if err != nil {
			apiError(w, http.StatusBadRequest, fmt.Sprintf("HostConfig.Binds: %v", err))
			return
		}
		mounts = append(mounts, m)
	}
	netMode, netN, ports := "none", "", []string(nil)
	if apiWantsNet(body.HostConfig.NetworkMode, len(body.HostConfig.PortBindings)) {
		netMode, netN = "boxnet", defaultNetName
		if _, err := os.Stat(netConfigPath(netN)); err != nil {
			apiError(w, http.StatusBadRequest, fmt.Sprintf("the network %q is not set up: run \"narwal net-init --net %s\" once as root, then create again", netN, netN))
			return
		}
		ports, err = apiPortsFromBindings(body.HostConfig.PortBindings)
		if err != nil {
			apiError(w, http.StatusBadRequest, err.Error())
			return
		}
	}
	spec := runSpec{
		Rootfs:   filepath.Join(imgDir, "rootfs"),
		BoxDir:   dir,
		Argv:     argv,
		Env:      imageEnv(cfg.Config.Env, body.Env),
		Cwd:      cwd,
		Hostname: host,
		Mounts:   mounts,
		Net:      netMode,
		NetName:  netN,
		Ports:    ports,
		User:     user,
		Labels:   body.Labels,
	}
	// The user has to be resolved before anything starts: the ids belong in the
	// namespace mapping, and a mapping cannot grow later (same reason launch
	// resolves it, but here it can still be refused with a clear answer).
	if user != "" {
		ids, err := resolveUser(spec.Rootfs, user)
		if err != nil {
			apiError(w, http.StatusBadRequest, err.Error())
			return
		}
		spec.UID, spec.GID, spec.Groups = ids.UID, ids.GID, ids.Groups
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		apiError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if err := writeSpec(dir, spec); err != nil {
		os.RemoveAll(dir)
		apiError(w, http.StatusInternalServerError, err.Error())
		return
	}
	st := boxState{
		Name: name, ID: newID(), Image: body.Image, ImageID: imageIDOf(body.Image),
		Argv: argv, Created: time.Now(),
	}
	if err := writeBoxState(dir, st); err != nil {
		os.RemoveAll(dir)
		apiError(w, http.StatusInternalServerError, err.Error())
		return
	}
	// The marker is what tells "created" from "exited" later: both have no
	// running pid.
	if err := os.WriteFile(filepath.Join(dir, "created"), nil, 0o644); err != nil {
		os.RemoveAll(dir)
		apiError(w, http.StatusInternalServerError, err.Error())
		return
	}
	apiJSONStatus(w, http.StatusCreated, map[string]any{"Id": st.ID, "Warnings": []string{}})
}

// apiRefuseCreate names what narwal cannot honour. An empty answer means the
// request is inside what narwal does.
func apiRefuseCreate(b apiCreateBody) string {
	switch {
	case b.Tty:
		return "a box started through the API runs detached, so a TTY would have no reader. Start it with \"narwal run -t\" for a terminal; attaching one to a running box is not implemented yet"
	case b.HostConfig.Privileged:
		return "narwal does not run privileged boxes: they would be the caller with a different root"
	case b.HostConfig.Memory > 0 || b.HostConfig.NanoCpus > 0:
		return "narwal applies no cgroup limits, so HostConfig.Memory and HostConfig.NanoCpus would be ignored. Remove them"
	case len(b.HostConfig.Devices) > 0:
		return "narwal does not pass devices into a box"
	case b.HostConfig.CgroupParent != "":
		return "narwal has no cgroups, so CgroupParent means nothing"
	case b.HostConfig.PidMode != "" && b.HostConfig.PidMode != "private":
		return fmt.Sprintf("narwal boxes always get their own pid namespace, so PidMode %q is refused", b.HostConfig.PidMode)
	case b.HostConfig.IpcMode != "" && b.HostConfig.IpcMode != "private":
		return fmt.Sprintf("narwal boxes always get their own ipc namespace, so IpcMode %q is refused", b.HostConfig.IpcMode)
	case len(b.HostConfig.CapAdd) > 0:
		return "narwal does not tune capabilities: CapAdd is refused, not half applied"
	case b.HostConfig.NetworkMode != "" && b.HostConfig.NetworkMode != "none" && b.HostConfig.NetworkMode != "default" && b.HostConfig.NetworkMode != "bridge":
		// "default" is docker's way of saying "whatever this daemon does", and
		// what narwal does is no network. Anything that names a network is
		// refused, because giving a box no network while the tool believes it
		// asked for one is the silent lie this API avoids.
		return fmt.Sprintf("narwal serves \"bridge\" and \"none\"; NetworkMode %q is refused rather than answered without it", b.HostConfig.NetworkMode)
	case len(b.HostConfig.PortBindings) > 0 && b.HostConfig.NetworkMode == "none":
		return "HostConfig.PortBindings needs a network to forward into, and NetworkMode \"none\" has none: drop the ports or leave the network mode to narwal"
	case b.HostConfig.RestartPolicy.Name != "" && b.HostConfig.RestartPolicy.Name != "no":
		return fmt.Sprintf("narwal restarts a box at start, not continuously, so RestartPolicy %q is refused", b.HostConfig.RestartPolicy.Name)
	}
	return ""
}

// apiWantsNet says whether the request asked for a network. "default" is
// docker's "whatever this daemon does", and narwal runs boxes without one - so
// only "bridge" names the bridge, and asking for a published port is a request
// for a network too: the docker CLI sends NetworkMode "default" together with
// PortBindings for a plain "docker run -p 8080:80" (measured 08.12.2026).
func apiWantsNet(mode string, bindings int) bool {
	return mode == "bridge" || (bindings > 0 && (mode == "" || mode == "default"))
}

// apiPortsFromBindings turns docker's PortBindings into the HOST:BOX list
// narwal forwards. A binding without a host port would be a random port, which
// narwal does not do, and a host IP is refused for the same reason as -p.
func apiPortsFromBindings(pb map[string][]apiPortBinding) ([]string, error) {
	keys := make([]string, 0, len(pb))
	for k := range pb {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var out []string
	for _, containerPort := range keys {
		boxPort, proto, ok := strings.Cut(containerPort, "/")
		if !ok {
			proto = "tcp"
		}
		if proto != "tcp" {
			return nil, fmt.Errorf("PortBindings %q: only tcp is forwarded", containerPort)
		}
		for _, bind := range pb[containerPort] {
			if bind.HostPort == "" {
				// docker's empty HostPort means "pick one"; the box records the
				// number when it starts, and "docker port" reads it there.
				out = append(out, "0:"+boxPort)
				continue
			}
			if bind.HostIP != "" && bind.HostIP != "0.0.0.0" && bind.HostIP != "::" {
				return nil, fmt.Errorf("PortBindings %q: binding a host address (%s) is not supported, only all interfaces", containerPort, bind.HostIP)
			}
			out = append(out, bind.HostPort+":"+boxPort)
		}
	}
	return out, nil
}

// apiArgv builds the command: an explicit entrypoint replaces the image's, an
// explicit cmd replaces its cmd, and an empty one keeps what the image says.
func apiArgv(b apiCreateBody, cfg imageConfig) []string {
	var argv []string
	switch {
	case len(b.Entrypoint) > 0:
		argv = append(argv, b.Entrypoint...)
		if len(b.Cmd) > 0 {
			argv = append(argv, b.Cmd...)
		} else {
			argv = append(argv, cfg.Config.Cmd...)
		}
	case len(b.Cmd) > 0:
		argv = append(argv, cfg.Config.Entrypoint...)
		argv = append(argv, b.Cmd...)
	default:
		argv = append(argv, cfg.Config.Entrypoint...)
		argv = append(argv, cfg.Config.Cmd...)
	}
	return argv
}

// apiRandomName is docker's shape: the image's own name, an underscore, six
// hex digits.
func apiRandomName(image string) string {
	base := image
	if i := strings.LastIndexByte(base, '/'); i >= 0 {
		base = base[i+1:]
	}
	if i := strings.IndexByte(base, ':'); i >= 0 {
		base = base[:i]
	}
	if base == "" || base == "scratch" {
		base = "box"
	}
	id := newID()
	if len(id) > 6 {
		id = id[:6]
	}
	return base + "_" + id
}

// serveStart runs the box in the background, the way docker start does.
func (s *apiServer) serveStart(w http.ResponseWriter, r *http.Request, ref string) {
	dir, err := apiFindBox(ref)
	if err != nil {
		apiError(w, http.StatusNotFound, err.Error())
		return
	}
	name := filepath.Base(dir)
	st, err := readBoxState(dir)
	if err != nil {
		apiError(w, http.StatusInternalServerError, fmt.Sprintf("%s has no status: %v", name, err))
		return
	}
	spec, ok := readSpecOf(dir)
	if !ok {
		apiError(w, http.StatusInternalServerError, fmt.Sprintf("%s has no spec.json any more", name))
		return
	}
	if boxPhase(dir, st) == "running" {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	// A fresh start: the old exit code would end wait immediately.
	os.Remove(filepath.Join(dir, "exit"))
	os.Remove(filepath.Join(dir, "created"))
	spec.BoxDir = dir
	// A bridge box needs its address before it starts: the init refuses to
	// come up without one, so the allocation happens here, the same way
	// "narwal run" and compose do it (reconcile first, then allocate under the
	// network's lock).
	if spec.Net == "boxnet" && spec.NetIP == "" {
		if spec.NetName == "" {
			spec.NetName = defaultNetName
		}
		c, err := loadNetConfig(spec.NetName)
		if err != nil {
			apiError(w, http.StatusInternalServerError, fmt.Sprintf("network %q: %v", spec.NetName, err))
			return
		}
		if err := ensureBridge(c); err != nil {
			apiError(w, http.StatusInternalServerError, fmt.Sprintf("network %s: %v (run \"narwal net-init\" once as root)", spec.NetName, err))
			return
		}
		reconcileNet(spec.NetName)
		ip, err := allocateOn(spec.NetName, name)
		if err != nil {
			apiError(w, http.StatusInternalServerError, err.Error())
			return
		}
		spec.NetIP = ip
	}
	if err := writeSpec(dir, spec); err != nil {
		apiError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if err := os.WriteFile(filepath.Join(dir, "log"), nil, 0o644); err != nil {
		apiError(w, http.StatusInternalServerError, err.Error())
		return
	}
	devNull, _ := os.OpenFile("/dev/null", os.O_RDWR, 0)
	if devNull != nil {
		defer devNull.Close()
	}
	if code := launch(dir, name, st.Image, spec.Net, spec.Argv, true, false, st.ID, true, devNull, devNull, s.logFile()); code != 0 {
		apiError(w, http.StatusInternalServerError, fmt.Sprintf("the box did not start (exit %d, see GET /containers/%s/logs)", code, name))
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// logFile is where launch writes what it has to say: the server's stderr.
func (s *apiServer) logFile() *os.File {
	if s.stderr != nil {
		return s.stderr
	}
	return os.Stderr
}

// serveWait holds the request open until the box ends, then answers the code.
func (s *apiServer) serveWait(w http.ResponseWriter, r *http.Request, ref string) {
	dir, err := apiFindBox(ref)
	if err != nil {
		apiError(w, http.StatusNotFound, err.Error())
		return
	}
	// The headers go out at once and the body only when the box ends: a docker
	// client blocks in Do() until it sees them, so a handler that waits first
	// makes "docker run" hang before it ever sends the start (measured
	// 08.12.2026 with the real CLI: it stopped between create and start).
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	flusher, _ := w.(http.Flusher)
	if flusher != nil {
		flusher.Flush()
	}
	enc := json.NewEncoder(w)
	for {
		if code, done := apiExitCode(dir); done {
			enc.Encode(map[string]any{"StatusCode": code, "Error": nil})
			return
		}
		select {
		case <-r.Context().Done():
			return
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// apiExitCode answers even when the box could not write its code: an exit file
// with nothing in it means the init was killed before it could, and docker
// reports a box that had to be killed as 137. Answering "still running" forever
// would be worse - a wait that never ends is a hang, not honesty.
func apiExitCode(dir string) (int, bool) {
	if code, done := readExitCode(dir); done {
		return code, true
	}
	st, err := readBoxState(dir)
	if err != nil {
		return 0, false
	}
	switch boxPhase(dir, st) {
	case "running", "created":
		return 0, false
	}
	// Not running and no code written: the init was killed before it could
	// write one (a stop in the first moments of a box). docker's number for a
	// box that had to be killed is 137.
	return 137, true
}

// serveKill sends one signal. docker's default here is SIGKILL.
func (s *apiServer) serveKill(w http.ResponseWriter, r *http.Request, ref string) {
	dir, err := apiFindBox(ref)
	if err != nil {
		apiError(w, http.StatusNotFound, err.Error())
		return
	}
	st, err := readBoxState(dir)
	if err != nil {
		apiError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if _, done := readExitCode(dir); done || !boxAlive(st.PID) || !boxIsProcess(st.PID, dir) {
		apiError(w, http.StatusConflict, fmt.Sprintf("You cannot kill a box that is not running: %s", ref))
		return
	}
	sig := syscall.SIGKILL
	if q := r.URL.Query().Get("signal"); q != "" {
		s2 := unix.SignalNum(q)
		if s2 == 0 {
			apiError(w, http.StatusBadRequest, fmt.Sprintf("Invalid signal: %s", q))
			return
		}
		sig = s2
	}
	if err := syscall.Kill(st.PID, sig); err != nil {
		apiError(w, http.StatusInternalServerError, err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// serveStop ends the box with SIGTERM, then SIGKILL after the timeout.
func (s *apiServer) serveStop(w http.ResponseWriter, r *http.Request, ref string) {
	dir, err := apiFindBox(ref)
	if err != nil {
		apiError(w, http.StatusNotFound, err.Error())
		return
	}
	st, err := readBoxState(dir)
	if err != nil {
		apiError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if boxPhase(dir, st) != "running" {
		// docker's answer for a box that is already down.
		w.WriteHeader(http.StatusNotModified)
		return
	}
	timeout := 10 * time.Second
	if q := r.URL.Query().Get("t"); q != "" {
		if n, err := time.ParseDuration(q + "s"); err == nil {
			timeout = n
		}
	}
	if err := stopBox(dir, filepath.Base(dir), timeout); err != nil {
		apiError(w, http.StatusInternalServerError, err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// serveRemove deletes the box directory; a running box needs force, as in
// docker.
func (s *apiServer) serveRemove(w http.ResponseWriter, r *http.Request, ref string) {
	dir, err := apiFindBox(ref)
	if err != nil {
		apiError(w, http.StatusNotFound, err.Error())
		return
	}
	name := filepath.Base(dir)
	st, err := readBoxState(dir)
	if err == nil && boxPhase(dir, st) == "running" {
		if !truthy(r.URL.Query().Get("force")) {
			apiError(w, http.StatusConflict, fmt.Sprintf("You cannot remove a running container %s. Stop the container before attempting removal or force remove", name))
			return
		}
		stopBox(dir, name, 5*time.Second)
	}
	if err := os.RemoveAll(dir); err != nil {
		apiError(w, http.StatusInternalServerError, err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// serveEvents streams what changes in the store: a box appears, starts, ends,
// disappears. There is no daemon recording it, so the stream is a poll of the
// directories - and it says so by only answering for changes from now on.
func (s *apiServer) serveEvents(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	flusher, _ := w.(http.Flusher)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)

	seen := map[string]string{}
	started := map[string]bool{}
	for id, phase := range apiPhases() {
		seen[id] = phase
		if phase != "created" {
			started[id] = true
		}
	}
	// The first health verdict of a box that already exists is not replayed;
	// the stream answers for changes from now on, like it does for phases.
	seenHealth := apiHealths()
	filters := apiEventFilters(r.URL.Query().Get("filters"))
	emit := func(action string, id, name, image string) bool {
		if !filters.allow(action, "container", id, name) {
			return true
		}
		ev := map[string]any{
			"Type":   "container",
			"Action": action,
			"status": action,
			"Actor": map[string]any{
				"ID":         id,
				"Attributes": map[string]string{"name": name, "image": image},
			},
			"scope":    "local",
			"time":     time.Now().Unix(),
			"timeNano": time.Now().UnixNano(),
		}
		return enc.Encode(ev) == nil
	}
	for {
		phases := apiPhases()
		ids := make([]string, 0, len(phases))
		for id := range phases {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		for _, id := range ids {
			phase := phases[id]
			prev, known := seen[id]
			if known && prev == phase {
				continue
			}
			name, image := apiBoxNames(id)
			if !known {
				if !emit("create", id, name, image) {
					return
				}
			}
			// A box that was created and ended between two polls never showed
			// as running; docker's stream would still have its start, so it is
			// sent before the die rather than left out.
			if phase != "created" && !started[id] {
				started[id] = true
				if !emit("start", id, name, image) {
					return
				}
			}
			if phase == "exited" && prev != "exited" {
				if !emit("die", id, name, image) {
					return
				}
			}
			seen[id] = phase
		}
		// Health is a second reading of the same directories: docker's stream
		// sends "health_status: <status>" whenever the verdict flips, and an
		// agent waiting on it needs nothing but this line.
		healths := apiHealths()
		for id, now := range healthFlips(seenHealth, healths) {
			name, image := apiBoxNames(id)
			if !emit("health_status: "+now, id, name, image) {
				return
			}
		}
		for id := range seenHealth {
			if _, still := healths[id]; !still {
				delete(seenHealth, id)
			}
		}
		for id, now := range healths {
			seenHealth[id] = now
		}
		for id := range seen {
			if _, still := phases[id]; !still {
				name, image := apiBoxNames(id)
				if !emit("destroy", id, name, image) {
					return
				}
				delete(seen, id)
				delete(started, id)
				delete(seenHealth, id)
			}
		}
		if flusher != nil {
			flusher.Flush()
		}
		select {
		case <-r.Context().Done():
			return
		case <-time.After(200 * time.Millisecond):
		}
	}
}

// apiPhases maps every box id to its phase.
func apiPhases() map[string]string {
	out := map[string]string{}
	entries, err := os.ReadDir(boxesDir())
	if err != nil {
		return out
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		dir := filepath.Join(boxesDir(), e.Name())
		st, err := readBoxState(dir)
		if err != nil {
			continue
		}
		if st.Name == "" {
			st.Name = e.Name()
		}
		out[boxID(st)] = boxPhase(dir, st)
	}
	return out
}

// healthFlips names the boxes whose verdict changed since the last poll. A box
// that appears with a verdict already (started between two polls) counts as a
// change too - docker's stream carries the first verdict as well, and an agent
// that waits for "unhealthy" must not miss a box that starts out unhealthy.
// A file that disappears is not a flip: there is nothing to report.
func healthFlips(prev, cur map[string]string) map[string]string {
	out := map[string]string{}
	for id, now := range cur {
		before, had := prev[id]
		if !had || before != now {
			out[id] = now
		}
	}
	return out
}

// apiHealths maps every box id to the health verdict its own init wrote. A box
// without the file is absent, not "none": the stream must stay silent for it.
func apiHealths() map[string]string {
	out := map[string]string{}
	entries, err := os.ReadDir(boxesDir())
	if err != nil {
		return out
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		dir := filepath.Join(boxesDir(), e.Name())
		st, err := readBoxState(dir)
		if err != nil {
			continue
		}
		if st.Name == "" {
			st.Name = e.Name()
		}
		if r, err := readHealth(dir); err == nil && r != nil {
			out[boxID(st)] = r.Status
		}
	}
	return out
}

// apiEventFilter is docker's ?filters= for the event stream. Until now the
// stream ignored it, so "docker events --filter event=health_status" would have
// printed everything; the three keys an agent actually sends are read here.
type apiEventFilter struct {
	events     []string
	types      []string
	containers []string
}

func apiEventFilters(raw string) apiEventFilter {
	var out apiEventFilter
	if raw == "" {
		return out
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		return out
	}
	out.events = apiFilterValues(m["event"])
	out.types = apiFilterValues(m["type"])
	out.containers = apiFilterValues(m["container"])
	return out
}

// allow compares the action's name, so "health_status" matches
// "health_status: healthy" the way docker's filter does.
func (f apiEventFilter) allow(action, typ, id, name string) bool {
	if len(f.types) > 0 && !contains(f.types, typ) {
		return false
	}
	if len(f.events) > 0 {
		ok := false
		for _, w := range f.events {
			if action == w || strings.HasPrefix(action, w+":") {
				ok = true
				break
			}
		}
		if !ok {
			return false
		}
	}
	if len(f.containers) > 0 {
		ok := false
		for _, w := range f.containers {
			if w == name || strings.TrimPrefix(w, "/") == name || strings.HasPrefix(id, strings.TrimPrefix(w, "/")) {
				ok = true
				break
			}
		}
		if !ok {
			return false
		}
	}
	return true
}

// apiBoxNames answers the name and image belonging to a box id, for an event
// that may be about a box that just disappeared.
func apiBoxNames(id string) (string, string) {
	entries, err := os.ReadDir(boxesDir())
	if err != nil {
		return "", ""
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		dir := filepath.Join(boxesDir(), e.Name())
		st, err := readBoxState(dir)
		if err != nil {
			continue
		}
		if st.Name == "" {
			st.Name = e.Name()
		}
		if boxID(st) == id {
			return st.Name, st.Image
		}
	}
	return "", ""
}
