//go:build linux

package narwal

import (
	"bufio"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gurucoyote/narwal/internal/version"
)

// The Docker Engine API, served so that an agent's tooling recognises narwal:
// the endpoints are docker's, the answers are narwal's. Nothing here builds a
// second engine - every handler ends in the functions the command itself uses
// (inspectOneBox, psEntries, imageEntries, pull, the box's log file). What
// narwal cannot do is answered with docker's error shape and a reason, never
// ignored (docs/design/docker-api.md).
const (
	apiVersion    = "1.43"
	apiMinVersion = "1.24"
)

// runAPI is "narwal api [--listen unix://PATH]". A command, not a service: the
// socket exists while the command runs.
func runAPI(args []string, stdout, stderr *os.File) int {
	listen := ""
	for i := 0; i < len(args); i++ {
		if v, ok := flagValue(args, &i, "--listen", ""); ok {
			listen = v
			continue
		}
		a := args[i]
		if a == "--help" || a == "-h" {
			fmt.Fprintln(stderr, "narwal api: serve the Docker Engine API on a socket")
			fmt.Fprintln(stderr, "usage: narwal api [--listen unix://PATH]")
			fmt.Fprintln(stderr, "  default: $XDG_RUNTIME_DIR/narwal/docker.sock, as root /run/narwal/docker.sock")
			fmt.Fprintln(stderr, "  what is served and what is refused: docs/design/docker-api.md")
			return 0
		}
		fmt.Fprintf(stderr, "narwal api: unknown argument %q (narwal api --help)\n", a)
		return 2
	}
	path, err := apiSocketPath(listen)
	if err != nil {
		fmt.Fprintf(stderr, "narwal api: %v\n", err)
		return 2
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		fmt.Fprintf(stderr, "narwal api: %v\n", err)
		return 1
	}
	// A socket left behind by a killed server is removed; a live one is not.
	if conn, err := net.DialTimeout("unix", path, 300*time.Millisecond); err == nil {
		conn.Close()
		fmt.Fprintf(stderr, "narwal api: %s is already served by another process\n", path)
		return 1
	}
	os.Remove(path)
	ln, err := net.Listen("unix", path)
	if err != nil {
		fmt.Fprintf(stderr, "narwal api: %v\n", err)
		return 1
	}
	if err := os.Chmod(path, 0o600); err != nil {
		fmt.Fprintf(stderr, "narwal api: %v\n", err)
		return 1
	}
	fmt.Fprintf(stderr, "narwal api: listening on unix://%s\n", path)
	srv := &http.Server{Handler: &apiServer{stderr: stderr}}
	err = srv.Serve(ln)
	os.Remove(path)
	if err != nil && err != http.ErrServerClosed {
		fmt.Fprintf(stderr, "narwal api: %v\n", err)
		return 1
	}
	return 0
}

// apiSocketPath turns --listen into a path. A port is refused: narwal has no
// authentication, and a socket is what DOCKER_HOST expects anyway.
func apiSocketPath(listen string) (string, error) {
	if listen == "" {
		if dir := os.Getenv("XDG_RUNTIME_DIR"); dir != "" {
			return filepath.Join(dir, "narwal", "docker.sock"), nil
		}
		if os.Geteuid() == 0 {
			return "/run/narwal/docker.sock", nil
		}
		return filepath.Join(os.TempDir(), "narwal-docker.sock"), nil
	}
	if strings.Contains(listen, "://") {
		rest, ok := strings.CutPrefix(listen, "unix://")
		if !ok {
			return "", fmt.Errorf("--listen takes unix://PATH: narwal opens no port")
		}
		return rest, nil
	}
	return listen, nil
}

type apiServer struct {
	stderr *os.File

	// exec sessions live as long as the server, like docker's: a tool starts
	// one and asks for its exit code afterwards.
	mu    sync.Mutex
	execs map[string]*apiExecSession
}

func (s *apiServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path := apiStripVersion(r.URL.Path)
	if s.stderr != nil {
		fmt.Fprintf(s.stderr, "narwal api: %s %s\n", r.Method, r.URL.RequestURI())
	}
	switch {
	case path == "/_ping":
		w.Header().Set("Api-Version", apiVersion)
		w.Header().Set("Docker-Experimental", "false")
		w.Header().Set("Builder-Version", "narwal")
		// The SDK reads the OS from this header, not from /version.
		w.Header().Set("OSType", "linux")
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		io.WriteString(w, "OK")
	case path == "/version":
		apiJSON(w, apiVersionDoc())
	case path == "/info":
		apiJSON(w, apiInfoDoc())
	case path == "/images/json":
		apiJSON(w, apiImageList())
	case path == "/images/create" && r.Method == http.MethodPost:
		s.servePull(w, r)
	case strings.HasPrefix(path, "/images/") && strings.HasSuffix(path, "/json"):
		s.serveImageInspect(w, strings.TrimSuffix(strings.TrimPrefix(path, "/images/"), "/json"))
	case path == "/containers/json":
		all := truthy(r.URL.Query().Get("all"))
		apiJSON(w, apiContainers(all, apiContainerFilters(r.URL.Query().Get("filters"))))
	case path == "/containers/create" && r.Method == http.MethodPost:
		s.serveCreate(w, r)
	case path == "/events":
		s.serveEvents(w, r)
	case path == "/networks" || strings.HasPrefix(path, "/networks/"):
		s.serveNetworks(w, r, strings.TrimPrefix(strings.TrimPrefix(path, "/networks"), "/"))
	case strings.HasPrefix(path, "/exec/"):
		rest := strings.TrimPrefix(path, "/exec/")
		switch {
		case strings.HasSuffix(rest, "/start"):
			s.serveExecStart(w, r, strings.TrimSuffix(rest, "/start"))
		case strings.HasSuffix(rest, "/json"):
			s.serveExecInspect(w, r, strings.TrimSuffix(rest, "/json"))
		default:
			apiNotServed(w, path)
		}
	case strings.HasPrefix(path, "/containers/"):
		rest := strings.TrimPrefix(path, "/containers/")
		switch {
		case strings.HasSuffix(rest, "/logs"):
			s.serveLogs(w, r, strings.TrimSuffix(rest, "/logs"))
		case strings.HasSuffix(rest, "/json"):
			s.serveInspect(w, strings.TrimSuffix(rest, "/json"))
		case strings.HasSuffix(rest, "/start"):
			s.serveStart(w, r, strings.TrimSuffix(rest, "/start"))
		case strings.HasSuffix(rest, "/wait"):
			s.serveWait(w, r, strings.TrimSuffix(rest, "/wait"))
		case strings.HasSuffix(rest, "/kill"):
			s.serveKill(w, r, strings.TrimSuffix(rest, "/kill"))
		case strings.HasSuffix(rest, "/stop"):
			s.serveStop(w, r, strings.TrimSuffix(rest, "/stop"))
		case strings.HasSuffix(rest, "/exec"):
			s.serveExecCreate(w, r, strings.TrimSuffix(rest, "/exec"))
		case strings.HasSuffix(rest, "/attach"):
			s.serveAttach(w, r, strings.TrimSuffix(rest, "/attach"))
		case strings.HasSuffix(rest, "/archive"):
			s.serveArchive(w, r, strings.TrimSuffix(rest, "/archive"))
		case r.Method == http.MethodDelete:
			s.serveRemove(w, r, rest)
		default:
			apiNotServed(w, path)
		}
	default:
		apiNotServed(w, path)
	}
}

// apiNotServed names what is missing instead of pretending the path exists.
func apiNotServed(w http.ResponseWriter, path string) {
	apiError(w, http.StatusNotFound, fmt.Sprintf(
		"narwal does not serve %s. It serves: /_ping, /version, /info, /images/json, "+
			"/images/create, /images/{name}/json, /containers/json, /containers/{id}/json, "+
			"/containers/create, /containers/{id}/start|wait|kill|stop|logs|attach|archive|exec, "+
			"/exec/{id}/start|json, /networks, DELETE /containers/{id} and /events "+
			"(docs/design/docker-api.md)", path))
}

// apiStripVersion drops the "/v1.43" every SDK puts in front of the path.
func apiStripVersion(p string) string {
	if len(p) < 4 || p[0] != '/' || p[1] != 'v' {
		return p
	}
	i := 2
	for i < len(p) && (p[i] >= '0' && p[i] <= '9' || p[i] == '.') {
		i++
	}
	if i == 2 || i >= len(p) || p[i] != '/' {
		return p
	}
	return p[i:]
}

func truthy(v string) bool {
	return v == "1" || v == "true" || v == "True"
}

// apiContainerFilters reads docker's filters parameter. Two shapes exist in the
// wild: an array of strings (what the CLI sends) and an object from value to
// true (what an SDK sends, and what a tool like testcontainers relies on). Only
// that second shape was read before, so every label filter was silently
// ignored and the list answered with every box.
type apiContainerFilter struct {
	labels []string
	names  []string
	health []string
	status []string
}

func apiContainerFilters(raw string) apiContainerFilter {
	var out apiContainerFilter
	if raw == "" {
		return out
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		return out
	}
	out.labels = apiFilterValues(m["label"])
	out.names = apiFilterValues(m["name"])
	// health and status are part of docker's container-list filter; an agent
	// that asks for "unhealthy" must not get the whole list back.
	out.health = apiFilterValues(m["health"])
	out.status = apiFilterValues(m["status"])
	return out
}

// apiFilterValues understands both shapes of one filter key.
func apiFilterValues(raw json.RawMessage) []string {
	if len(raw) == 0 {
		return nil
	}
	var arr []string
	if err := json.Unmarshal(raw, &arr); err == nil {
		return arr
	}
	var arrOfMaps []map[string]bool
	if err := json.Unmarshal(raw, &arrOfMaps); err == nil {
		var out []string
		for _, one := range arrOfMaps {
			for k := range one {
				out = append(out, k)
			}
		}
		sort.Strings(out)
		return out
	}
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err == nil {
		out := make([]string, 0, len(obj))
		for k := range obj {
			out = append(out, k)
		}
		sort.Strings(out)
		return out
	}
	return nil
}

// apiJSONStatus is apiJSON with a status other than 200, for create's 201.
func apiJSONStatus(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	enc.Encode(v)
}

func apiJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	enc.Encode(v)
}

func apiError(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(map[string]string{"message": msg})
}

func apiVersionDoc() map[string]any {
	return map[string]any{
		"Platform":      map[string]string{"Name": "narwal"},
		"Components":    []map[string]any{{"Name": "narwal", "Version": version.Get(), "Details": map[string]string{"ApiVersion": apiVersion}}},
		"Version":       version.Get(),
		"ApiVersion":    apiVersion,
		"MinAPIVersion": apiMinVersion,
		"GitCommit":     "",
		"GoVersion":     runtime.Version(),
		"Os":            "linux",
		"Arch":          runtime.GOARCH,
		"KernelVersion": readTrimmed("/proc/sys/kernel/osrelease"),
		"BuildTime":     "",
		"Experimental":  false,
	}
}

func apiInfoDoc() map[string]any {
	boxes, _ := psEntries(true, time.Now())
	running := 0
	for _, b := range boxes {
		if b.State == "running" {
			running++
		}
	}
	images, _ := imageEntries()
	host, _ := os.Hostname()
	return map[string]any{
		"ID":                 host,
		"Name":               host,
		"Containers":         len(boxes),
		"ContainersRunning":  running,
		"ContainersPaused":   0,
		"ContainersStopped":  len(boxes) - running,
		"Images":             len(images),
		"Driver":             "narwal-overlay",
		"DriverStatus":       [][]string{{"narwal", "no daemon, no cgroups"}},
		"ServerVersion":      version.Get(),
		"OperatingSystem":    "linux",
		"OSType":             "linux",
		"Architecture":       runtime.GOARCH,
		"NCPU":               runtime.NumCPU(),
		"MemTotal":           0,
		"MemoryLimit":        false,
		"SwapLimit":          false,
		"CpuCfsPeriod":       false,
		"CpuCfsQuota":        false,
		"KernelMemory":       false,
		"SecurityOptions":    []string{"name=seccomp,profile=narwal-deny"},
		"CgroupDriver":       "",
		"CgroupVersion":      "",
		"IndexServerAddress": "https://index.docker.io/v1/",
	}
}

// --- Images ---------------------------------------------------------------

type apiImage struct {
	ID         string            `json:"Id"`
	ParentID   string            `json:"ParentId"`
	RepoTags   []string          `json:"RepoTags"`
	Created    int64             `json:"Created"`
	Size       int64             `json:"Size"`
	SharedSize int64             `json:"SharedSize"`
	Labels     map[string]string `json:"Labels"`
	Containers int               `json:"Containers"`
}

// apiImageList walks the store the way imageEntries does, but keeps the numbers
// docker's JSON carries: bytes, not "5,3 MB", and seconds since the epoch.
func apiImageList() []apiImage {
	dirs, err := os.ReadDir(imagesDir())
	if err != nil {
		return []apiImage{}
	}
	out := []apiImage{}
	for _, d := range dirs {
		if !d.IsDir() {
			continue
		}
		own := filepath.Join(imagesDir(), d.Name())
		dir := imageDirResolved(d.Name())
		ref := readRefLine(own)
		if ref == "" {
			ref = readRefLine(dir)
		}
		digest := readTrimmed(filepath.Join(dir, "manifest-digest"))
		size := dirSize(filepath.Join(dir, "rootfs"))
		created := fileTime(filepath.Join(dir, "image.json"))
		tags := []string{}
		for _, d2 := range dirs {
			if !d2.IsDir() {
				continue
			}
			other := filepath.Join(imagesDir(), d2.Name())
			if imageDirResolved(d2.Name()) != dir {
				continue
			}
			if t := readRefLine(other); t != "" && t != ref {
				tags = append(tags, t)
			}
		}
		if ref != "" {
			tags = append([]string{ref}, tags...)
		}
		labels := map[string]string{}
		if cfg, err := readImageConfig(dir); err == nil {
			for k, v := range cfg.Config.Labels {
				labels[k] = v
			}
		}
		out = append(out, apiImage{
			ID:       shortID(digest),
			RepoTags: tags,
			Created:  created.Unix(),
			Size:     size,
			Labels:   labels,
		})
	}
	return out
}

// serveImageInspect answers with the document "narwal inspect" already builds.
func (s *apiServer) serveImageInspect(w http.ResponseWriter, ref string) {
	r, err := parseRef(ref)
	if err != nil {
		apiError(w, http.StatusBadRequest, fmt.Sprintf("no such image: %s", ref))
		return
	}
	doc, ok := inspectOneImage(r)
	if !ok {
		apiError(w, http.StatusNotFound, fmt.Sprintf("no such image: %s", ref))
		return
	}
	// The CLI's own table shows a readable size, docker's API a number of
	// bytes, and a tool that decodes it into an int refuses the string
	// (measured 08.12.2026: testcontainers stopped with "cannot unmarshal
	// string into Go struct field ImageInspect.Size of type int64").
	b, _ := json.Marshal(doc)
	var m map[string]any
	json.Unmarshal(b, &m)
	imgSize := dirSize(filepath.Join(imageDirResolved(r.key()), "rootfs"))
	m["Size"] = imgSize
	m["VirtualSize"] = imgSize
	apiJSON(w, m)
}

// servePull streams the pull's progress as the JSON lines an SDK reads.
func (s *apiServer) servePull(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	name := q.Get("fromImage")
	if name == "" {
		apiError(w, http.StatusBadRequest, "fromImage is required")
		return
	}
	if tag := q.Get("tag"); tag != "" && !strings.Contains(name[strings.LastIndexByte(name, '/')+1:], ":") {
		name += ":" + tag
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	flusher, _ := w.(http.Flusher)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)

	pr, pw := io.Pipe()
	done := make(chan struct{})
	go func() {
		defer close(done)
		sc := bufio.NewScanner(pr)
		sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
		for sc.Scan() {
			line := strings.TrimSpace(strings.TrimPrefix(sc.Text(), "narwal: "))
			if line == "" {
				continue
			}
			snap := map[string]any{"status": line, "id": "", "progressDetail": map[string]any{}}
			if strings.HasPrefix(line, "layer ") {
				if f := strings.Fields(line); len(f) >= 3 {
					snap["id"] = f[2]
				}
			}
			if err := enc.Encode(snap); err != nil {
				io.Copy(io.Discard, pr)
				return
			}
			if flusher != nil {
				flusher.Flush()
			}
		}
	}()
	before := apiImageDigest(name)
	_, err := pull(name, pw)
	pw.Close()
	<-done
	if err != nil {
		enc.Encode(map[string]any{"error": err.Error(), "errorDetail": map[string]string{"message": err.Error()}})
		return
	}
	// Docker's two answers differ and tools read them: nothing new was pulled,
	// or a fresh image was.
	status := "Downloaded newer image for " + name
	if after := apiImageDigest(name); before != "" && before == after {
		status = "Image is up to date for " + name
	}
	enc.Encode(map[string]any{"status": status, "progressDetail": map[string]any{}})
}

// apiImageDigest answers with the manifest digest the store holds for a name,
// so the pull can tell "already there" from "just fetched".
func apiImageDigest(name string) string {
	r, err := parseRef(name)
	if err != nil {
		return ""
	}
	return readTrimmed(filepath.Join(imageDirResolved(r.key()), "manifest-digest"))
}

// --- Containers -----------------------------------------------------------

type apiPort struct {
	IP          string `json:"IP,omitempty"`
	PrivatePort uint16 `json:"PrivatePort"`
	PublicPort  uint16 `json:"PublicPort,omitempty"`
	Type        string `json:"Type"`
}

type apiContainer struct {
	ID         string            `json:"Id"`
	Names      []string          `json:"Names"`
	Image      string            `json:"Image"`
	ImageID    string            `json:"ImageId"`
	Command    string            `json:"Command"`
	Created    int64             `json:"Created"`
	State      string            `json:"State"`
	Status     string            `json:"Status"`
	Ports      []apiPort         `json:"Ports"`
	Labels     map[string]string `json:"Labels"`
	NetworkKit map[string]any    `json:"-"`
	Networks   []string          `json:"-"`
}

// apiContainers is the list "docker ps" shows, with the labels an agent filters
// on. A manager such as Testcontainers finds its boxes by them.
func apiContainers(all bool, f apiContainerFilter) []apiContainer {
	boxes, err := psEntries(all, time.Now())
	if err != nil {
		return []apiContainer{}
	}
	out := []apiContainer{}
	for _, b := range boxes {
		labels := map[string]string{}
		for _, kv := range strings.Split(b.Labels, ",") {
			if kv == "" {
				continue
			}
			if k, v, ok := strings.Cut(kv, "="); ok {
				labels[k] = v
			}
		}
		if !apiLabelsMatch(labels, f.labels) || !apiNameMatchesFilter(f.names, []string{b.Names}) {
			continue
		}
		if len(f.status) > 0 && !contains(f.status, b.State) {
			continue
		}
		if len(f.health) > 0 {
			health := "none"
			if b.Health != nil {
				health = b.Health.Status
			}
			if !contains(f.health, health) {
				continue
			}
		}
		dir := boxDir(b.Names)
		st, _ := readBoxState(dir)
		spec, _ := readSpecOf(dir)
		state := b.State
		out = append(out, apiContainer{
			ID:      b.ID,
			Names:   []string{"/" + b.Names},
			Image:   b.Image,
			ImageID: b.ImageID,
			Command: b.Command,
			Created: st.Created.Unix(),
			State:   state,
			Status:  b.Status,
			Ports:   apiPorts(spec.Ports),
			Labels:  labels,
		})
	}
	return out
}

// apiNameMatchesFilter follows docker: a name filter matches a substring, with
// or without the leading slash.
func apiNameMatchesFilter(want []string, names []string) bool {
	if len(want) == 0 {
		return true
	}
	for _, w := range want {
		w = strings.TrimPrefix(w, "/")
		for _, n := range names {
			if strings.Contains(strings.TrimPrefix(n, "/"), w) {
				return true
			}
		}
	}
	return false
}

func apiLabelsMatch(have map[string]string, want []string) bool {
	for _, w := range want {
		k, v, both := strings.Cut(w, "=")
		got, ok := have[k]
		if both {
			if !ok || got != v {
				return false
			}
			continue
		}
		if !ok {
			return false
		}
	}
	return true
}

func apiPorts(ports []string) []apiPort {
	out := []apiPort{}
	for _, p := range ports {
		ip, hostPort, boxPort, proto, err := splitPort(p)
		if err != nil {
			continue
		}
		pub, _ := strconv.ParseUint(hostPort, 10, 16)
		priv, _ := strconv.ParseUint(boxPort, 10, 16)
		out = append(out, apiPort{IP: ip, PrivatePort: uint16(priv), PublicPort: uint16(pub), Type: proto})
	}
	return out
}

// apiFindBox resolves a name, an id or an id prefix to the box directory, the
// way docker takes both.
func apiFindBox(ref string) (string, error) {
	ref = strings.TrimPrefix(ref, "/")
	if ref == "" {
		return "", fmt.Errorf("no container named")
	}
	if dir := boxDir(ref); dirExists(dir) {
		return dir, nil
	}
	entries, err := os.ReadDir(boxesDir())
	if err != nil {
		return "", fmt.Errorf("no such container: %s", ref)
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
		if strings.HasPrefix(boxID(st), ref) {
			return dir, nil
		}
	}
	return "", fmt.Errorf("no such container: %s", ref)
}

// serveInspect wraps the document "narwal inspect" builds in the fields the
// SDKs read first (Config.Image, HostConfig, NetworkSettings.Networks).
func (s *apiServer) serveInspect(w http.ResponseWriter, ref string) {
	dir, err := apiFindBox(ref)
	if err != nil {
		apiError(w, http.StatusNotFound, err.Error())
		return
	}
	name := filepath.Base(dir)
	doc, ok := inspectOneBox(dir, name)
	if !ok {
		apiError(w, http.StatusNotFound, fmt.Sprintf("%s has no status", name))
		return
	}
	b, _ := json.Marshal(doc)
	var m map[string]any
	json.Unmarshal(b, &m)
	spec, _ := readSpecOf(dir)
	cfg, _ := m["Config"].(map[string]any)
	if cfg == nil {
		cfg = map[string]any{}
	}
	cfg["Image"] = doc.Image
	if spec.Labels != nil {
		cfg["Labels"] = spec.Labels
	} else {
		cfg["Labels"] = map[string]string{}
	}
	m["Config"] = cfg
	binds := []string{}
	for _, mt := range spec.Mounts {
		binds = append(binds, mt.Src+":"+mt.Dst)
	}
	m["HostConfig"] = map[string]any{
		"Binds":        binds,
		"NetworkMode":  apiNetworkMode(spec.Net),
		"PortBindings": apiPortBindings(spec.Ports),
		"AutoRemove":   false,
		"Privileged":   false,
	}
	networks := map[string]any{}
	settings := map[string]any{"Networks": networks}
	if spec.Net == "boxnet" && spec.NetIP != "" {
		name := spec.NetName
		if name == "" {
			name = defaultNetName
		}
		networks[name] = map[string]any{
			"NetworkID":   name,
			"IPAddress":   spec.NetIP,
			"IPPrefixLen": 16,
			"Gateway":     "",
		}
		settings["IPAddress"] = spec.NetIP
	}
	ports := map[string]any{}
	for _, p := range spec.Ports {
		_, hostPort, boxPort, proto, err := splitPort(p)
		if err != nil {
			continue
		}
		key := boxPort + "/" + proto
		ports[key] = append(apiAnyList(ports[key]), map[string]string{"HostIp": "0.0.0.0", "HostPort": hostPort})
	}
	settings["Ports"] = ports
	m["NetworkSettings"] = settings
	apiJSON(w, m)
}

// apiNetworkMode is what a docker tool expects to read: narwal's own boxnet is
// the bridge, and "none" is "none".
func apiNetworkMode(net string) string {
	if net == "boxnet" {
		return "bridge"
	}
	if net == "" {
		return "none"
	}
	return net
}

// apiPortBindings is HostConfig.PortBindings as docker writes it, so a tool can
// read back what it asked for.
func apiPortBindings(ports []string) map[string]any {
	out := map[string]any{}
	for _, p := range ports {
		_, hostPort, boxPort, proto, err := splitPort(p)
		if err != nil {
			continue
		}
		key := boxPort + "/" + proto
		out[key] = append(apiAnyList(out[key]), map[string]string{"HostIp": "0.0.0.0", "HostPort": hostPort})
	}
	return out
}

// apiAnyList narrows the any a JSON map gives back to a list.
func apiAnyList(v any) []map[string]string {
	if l, ok := v.([]map[string]string); ok {
		return l
	}
	return nil
}

// serveLogs streams the box's log in docker's frame format: 8 bytes of header
// (stream, three zero bytes, big-endian length) and then the bytes. narwal's
// boxes write both streams into one file, so every frame is stdout; the
// separation docker offers does not exist here and is not faked.
func (s *apiServer) serveLogs(w http.ResponseWriter, r *http.Request, ref string) {
	dir, err := apiFindBox(ref)
	if err != nil {
		apiError(w, http.StatusNotFound, err.Error())
		return
	}
	f, err := os.Open(filepath.Join(dir, "log"))
	if err != nil && !os.IsNotExist(err) {
		apiError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if f != nil {
		defer f.Close()
	}
	if os.IsNotExist(err) {
		// A box that has not written a line yet: an empty stream, not an error.
		f = nil
	}

	w.Header().Set("Content-Type", "application/vnd.docker.raw-stream")
	w.WriteHeader(http.StatusOK)
	flusher, _ := w.(http.Flusher)

	q := r.URL.Query()
	if tail := q.Get("tail"); tail != "" && tail != "all" && f != nil {
		if n, err := strconv.ParseInt(tail, 10, 64); err == nil && n > 0 {
			if st, err := f.Stat(); err == nil && st.Size() > n {
				f.Seek(st.Size()-n, io.SeekStart)
			}
		}
	}
	follow := truthy(q.Get("follow"))
	buf := make([]byte, 32*1024)
	for {
		if f != nil {
			n, err := f.Read(buf)
			if n > 0 {
				apiWriteFrame(w, buf[:n])
				if flusher != nil {
					flusher.Flush()
				}
			}
			if err != nil && err != io.EOF {
				return
			}
		}
		if !follow {
			return
		}
		// Still running: the file grows. Done: the stream ends.
		st, err := readBoxState(dir)
		if err != nil || !boxAlive(st.PID) {
			if _, done := readExitCode(dir); done {
				return
			}
		}
		select {
		case <-r.Context().Done():
			return
		case <-time.After(200 * time.Millisecond):
		}
	}
}

// apiHijack takes the connection over and answers docker's upgrade handshake:
// from here on the bytes are the stream, not HTTP.
func apiHijack(w http.ResponseWriter) (net.Conn, *bufio.ReadWriter, error) {
	h, ok := w.(http.Hijacker)
	if !ok {
		return nil, nil, fmt.Errorf("the connection cannot be handed over")
	}
	conn, brw, err := h.Hijack()
	if err != nil {
		return nil, nil, err
	}
	_, err = fmt.Fprint(conn, "HTTP/1.1 101 UPGRADED\r\n"+
		"Content-Type: application/vnd.docker.raw-stream\r\n"+
		"Connection: Upgrade\r\n"+
		"Upgrade: tcp\r\n\r\n")
	if err != nil {
		conn.Close()
		return nil, nil, err
	}
	return conn, brw, nil
}

func apiWriteFrameErr(w io.Writer, payload []byte) error {
	var hdr [8]byte
	hdr[0] = 1 // stdout
	binary.BigEndian.PutUint32(hdr[4:], uint32(len(payload)))
	if _, err := w.Write(hdr[:]); err != nil {
		return err
	}
	_, err := w.Write(payload)
	return err
}

func apiWriteFrame(w io.Writer, payload []byte) {
	var hdr [8]byte
	hdr[0] = 1 // stdout
	binary.BigEndian.PutUint32(hdr[4:], uint32(len(payload)))
	w.Write(hdr[:])
	w.Write(payload)
}
