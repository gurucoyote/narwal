//go:build linux

package narwal

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// seedImage puts an image in the store without pulling one: the config is what
// create reads (Env, Cmd, Entrypoint, WorkingDir, User).
func seedAPIImage(t *testing.T, name, configJSON string) {
	t.Helper()
	r, err := parseRef(name)
	if err != nil {
		t.Fatal(err)
	}
	dir := imageDir(r.key())
	if err := os.MkdirAll(filepath.Join(dir, "rootfs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "image.json"), []byte(configJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "ref"), []byte(name+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "manifest-digest"), []byte("sha256:deadbeef\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

// A field narwal cannot honour is named in the answer. An ignored Memory limit
// would be a lie about the box.
func TestAPICreateRefusesWhatItCannotDo(t *testing.T) {
	cases := []struct {
		name string
		body apiCreateBody
		want string
	}{
		{"tty", apiCreateBody{Tty: true}, "TTY"},
		{"privileged", apiCreateBody{HostConfig: apiHostConfig{Privileged: true}}, "privileged"},
		{"ports on none", apiCreateBody{HostConfig: apiHostConfig{
			NetworkMode:  "none",
			PortBindings: map[string][]apiPortBinding{"80/tcp": {{HostPort: "8080"}}},
		}}, "PortBindings"},
	}
	for _, c := range cases {
		if msg := apiRefuseCreate(c.body); !strings.Contains(msg, c.want) {
			t.Errorf("%s: refusal %q does not name %q", c.name, msg, c.want)
		}
	}

	// The ports themselves are translated, and what cannot be forwarded is
	// named there: a random host port and anything but tcp.
	random, err := apiPortsFromBindings(map[string][]apiPortBinding{"80/tcp": {{HostPort: ""}}})
	if err != nil || len(random) != 1 || random[0] != "0:80" {
		t.Errorf("random port: %v (%v), want [0:80]", random, err)
	}
	if _, err := apiPortsFromBindings(map[string][]apiPortBinding{"53/udp": {{HostPort: "5353"}}}); err == nil ||
		!strings.Contains(err.Error(), "tcp") {
		t.Errorf("udp port: %v", err)
	}
	if _, err := apiPortsFromBindings(map[string][]apiPortBinding{"80/tcp": {{HostIP: "127.0.0.1", HostPort: "8080"}}}); err == nil ||
		!strings.Contains(err.Error(), "host address") {
		t.Errorf("host address: %v", err)
	}

	var withMemory apiCreateBody
	withMemory.HostConfig.Memory = 512 << 20
	if msg := apiRefuseCreate(withMemory); !strings.Contains(msg, "cgroup") {
		t.Errorf("memory: %q", msg)
	}
	var withNet apiCreateBody
	withNet.HostConfig.NetworkMode = "host"
	if msg := apiRefuseCreate(withNet); !strings.Contains(msg, "NetworkMode") {
		t.Errorf("network: %q", msg)
	}
	var onBridge apiCreateBody
	onBridge.HostConfig.NetworkMode = "bridge"
	onBridge.HostConfig.PortBindings = map[string][]apiPortBinding{"80/tcp": {{HostPort: "8080"}}}
	if msg := apiRefuseCreate(onBridge); msg != "" {
		t.Errorf("bridge with a port was refused: %q", msg)
	}
	ports, err := apiPortsFromBindings(onBridge.HostConfig.PortBindings)
	if err != nil || len(ports) != 1 || ports[0] != "8080:80" {
		t.Errorf("PortBindings -> %v (%v), want [8080:80]", ports, err)
	}
	var withRestart apiCreateBody
	withRestart.HostConfig.RestartPolicy.Name = "always"
	if msg := apiRefuseCreate(withRestart); !strings.Contains(msg, "RestartPolicy") {
		t.Errorf("restart: %q", msg)
	}
	var plain apiCreateBody
	plain.HostConfig.NetworkMode = "none"
	if msg := apiRefuseCreate(plain); msg != "" {
		t.Errorf("a plain request was refused: %q", msg)
	}
}

// The entrypoint/cmd combinations follow docker: an explicit entrypoint wins,
// an explicit cmd replaces the image's, an empty one keeps the image.
func TestAPIArgvFollowsDocker(t *testing.T) {
	cfg := imageConfig{}
	cfg.Config.Entrypoint = []string{"/entry"}
	cfg.Config.Cmd = []string{"default"}
	cases := []struct {
		name string
		body apiCreateBody
		want string
	}{
		{"nothing given", apiCreateBody{}, "/entry default"},
		{"cmd only", apiCreateBody{Cmd: []string{"echo", "hi"}}, "/entry echo hi"},
		{"entrypoint resets cmd", apiCreateBody{Entrypoint: []string{"/bin/sh"}}, "/bin/sh default"},
		{"both", apiCreateBody{Entrypoint: []string{"/bin/sh"}, Cmd: []string{"-c", "id"}}, "/bin/sh -c id"},
	}
	for _, c := range cases {
		if got := strings.Join(apiArgv(c.body, cfg), " "); got != c.want {
			t.Errorf("%s: argv %q, want %q", c.name, got, c.want)
		}
	}
}

func TestAPIRandomNameShape(t *testing.T) {
	got := apiRandomName("docker.io/library/alpine:3.20")
	if !strings.HasPrefix(got, "alpine_") || len(got) != len("alpine_")+6 {
		t.Errorf("random name %q, want alpine_xxxxxx", got)
	}
	if err := validName("box", got); err != nil {
		t.Errorf("the generated name is not valid: %v", err)
	}
}

// create writes a box that is not running: spec.json, status.json and the
// marker that says "created", not "exited".
func TestAPICreateMakesAStoppedBox(t *testing.T) {
	t.Setenv("NARWAL_ROOT", t.TempDir())
	seedAPIImage(t, "alpine:3.20", `{"config":{"Env":["PATH=/bin"],"Cmd":["echo","from-image"],"WorkingDir":"/w"}}`)

	srv := httptest.NewServer(&apiServer{})
	defer srv.Close()
	body := `{"Image":"alpine:3.20","Cmd":[],"Env":["ADDED=1"],"Labels":{"who":"agent"}}`
	resp, err := http.Post(srv.URL+"/v1.43/containers/create?name=made", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("status %d", resp.StatusCode)
	}
	var out struct {
		ID string
	}
	json.NewDecoder(resp.Body).Decode(&out)
	if out.ID == "" {
		t.Error("no Id in the answer")
	}

	dir := filepath.Join(storeRoot(), "boxes", "made")
	spec, ok := readSpecOf(dir)
	if !ok {
		t.Fatal("no spec.json")
	}
	if strings.Join(spec.Argv, " ") != "echo from-image" {
		t.Errorf("argv %v, want the image's cmd", spec.Argv)
	}
	if spec.Cwd != "/w" {
		t.Errorf("cwd %q, want the image's working dir", spec.Cwd)
	}
	if spec.Labels["who"] != "agent" {
		t.Errorf("labels %v", spec.Labels)
	}
	hasAdded := false
	for _, kv := range spec.Env {
		if kv == "ADDED=1" {
			hasAdded = true
		}
	}
	if !hasAdded {
		t.Errorf("env %v does not carry the request's variable", spec.Env)
	}
	st, err := readBoxState(dir)
	if err != nil {
		t.Fatal(err)
	}
	if phase := boxPhase(dir, st); phase != "created" {
		t.Errorf("phase %q, want created", phase)
	}

	// The list shows it as created, and a second box of that name is refused.
	if got := apiContainers(true, apiContainerFilter{}); len(got) != 1 || got[0].State != "created" {
		t.Errorf("containers: %+v", got)
	}
	resp2, err := http.Post(srv.URL+"/containers/create?name=made", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	resp2.Body.Close()
	if resp2.StatusCode != http.StatusConflict {
		t.Errorf("duplicate name: status %d, want 409", resp2.StatusCode)
	}

	// rm takes it away; a second rm says it is gone.
	req, _ := http.NewRequest(http.MethodDelete, srv.URL+"/containers/made", nil)
	resp3, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp3.Body.Close()
	if resp3.StatusCode != http.StatusNoContent {
		t.Errorf("delete: status %d", resp3.StatusCode)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Error("the box directory survived the delete")
	}
}

// An image that is not in the store is named as such, with the way to get it.
func TestAPICreateNeedsTheImage(t *testing.T) {
	t.Setenv("NARWAL_ROOT", t.TempDir())
	srv := httptest.NewServer(&apiServer{})
	defer srv.Close()
	resp, err := http.Post(srv.URL+"/containers/create", "application/json",
		strings.NewReader(`{"Image":"nowhere:1"}`))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("status %d, want 404", resp.StatusCode)
	}
	var e struct{ Message string }
	json.NewDecoder(resp.Body).Decode(&e)
	if !strings.Contains(e.Message, "images/create") {
		t.Errorf("the answer does not say how to get the image: %q", e.Message)
	}
}

// wait answers the exit code once the box has written it.
func TestAPIWaitAnswersTheExitCode(t *testing.T) {
	t.Setenv("NARWAL_ROOT", t.TempDir())
	seedBox(t, storeRoot(), "done", nil)
	dir := filepath.Join(storeRoot(), "boxes", "done")
	if err := os.WriteFile(filepath.Join(dir, "exit"), []byte("7\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(&apiServer{})
	defer srv.Close()
	resp, err := http.Post(srv.URL+"/containers/done/wait", "application/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out struct{ StatusCode int }
	json.NewDecoder(resp.Body).Decode(&out)
	if out.StatusCode != 7 {
		t.Errorf("StatusCode %d, want 7", out.StatusCode)
	}
}
