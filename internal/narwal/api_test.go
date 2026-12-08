//go:build linux

package narwal

import (
	"encoding/binary"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Every SDK puts the API version in front of the path; a path that only looks
// like one must stay untouched.
func TestAPIStripVersion(t *testing.T) {
	cases := map[string]string{
		"/v1.43/containers/json": "/containers/json",
		"/v1.24/_ping":           "/_ping",
		"/containers/json":       "/containers/json",
		"/v1.43":                 "/v1.43", // no path behind it: not a prefix
		"/version":               "/version",
	}
	for in, want := range cases {
		if got := apiStripVersion(in); got != want {
			t.Errorf("apiStripVersion(%q) = %q, want %q", in, got, want)
		}
	}
}

// A socket, never a port: narwal has no authentication.
func TestAPISocketPath(t *testing.T) {
	if p, err := apiSocketPath("unix:///run/x.sock"); err != nil || p != "/run/x.sock" {
		t.Errorf("unix:// -> %q, %v", p, err)
	}
	if p, err := apiSocketPath("/run/x.sock"); err != nil || p != "/run/x.sock" {
		t.Errorf("bare path -> %q, %v", p, err)
	}
	if _, err := apiSocketPath("tcp://127.0.0.1:2375"); err == nil {
		t.Error("a tcp listen must be refused")
	}
}

// fakeBox writes the files a box leaves behind, without starting one.
func seedBox(t *testing.T, root, name string, labels map[string]string) {
	t.Helper()
	dir := filepath.Join(root, "boxes", name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	st := boxState{
		Name: name, ID: name + "-id", PID: 0,
		Image: "alpine:3.20", ImageID: "sha256:abc",
		Argv:    []string{"/bin/sh", "-c", "echo hi"},
		Created: time.Unix(1700000000, 0), ExitCode: 0, Exited: true,
	}
	if err := writeBoxState(dir, st); err != nil {
		t.Fatal(err)
	}
	spec := runSpec{Argv: st.Argv, Labels: labels, Net: "none"}
	b, _ := json.Marshal(spec)
	if err := os.WriteFile(filepath.Join(dir, "spec.json"), b, 0o644); err != nil {
		t.Fatal(err)
	}
}

// The list carries what an agent filters on: its own label, the id, the state.
func TestAPIContainersCarriesLabels(t *testing.T) {
	t.Setenv("NARWAL_ROOT", t.TempDir())
	seedBox(t, storeRoot(), "mine", map[string]string{"com.docker.compose.service": "web", "who": "agent"})
	seedBox(t, storeRoot(), "other", map[string]string{"who": "human"})

	all := apiContainers(true, apiContainerFilter{})
	if len(all) != 2 {
		t.Fatalf("want 2 containers, got %d: %+v", len(all), all)
	}
	var mine *apiContainer
	for i := range all {
		if all[i].Names[0] == "/mine" {
			mine = &all[i]
		}
	}
	if mine == nil {
		t.Fatal("box mine is missing from the list")
	}
	if mine.Labels["who"] != "agent" || mine.Labels["com.docker.compose.service"] != "web" {
		t.Errorf("labels are not carried: %+v", mine.Labels)
	}
	if mine.State != "exited" {
		t.Errorf("state = %q, want exited", mine.State)
	}
	if mine.Created != 1700000000 {
		t.Errorf("created = %d, want the state's unix time", mine.Created)
	}

	only := apiContainers(true, apiContainerFilter{labels: []string{"who=agent"}})
	if len(only) != 1 || only[0].Names[0] != "/mine" {
		t.Errorf("label filter who=agent -> %+v", only)
	}
	if got := apiContainers(true, apiContainerFilter{labels: []string{"com.docker.compose.service"}}); len(got) != 1 {
		t.Errorf("a key-only filter must keep the box that has the key, got %d", len(got))
	}
	if got := apiContainers(true, apiContainerFilter{labels: []string{"who=nobody"}}); len(got) != 0 {
		t.Errorf("a filter that matches nothing returned %d entries", len(got))
	}
}

// The log stream is docker's framing: stream byte, three zero bytes, a
// big-endian length, then the payload.
func TestAPILogsAreFramed(t *testing.T) {
	t.Setenv("NARWAL_ROOT", t.TempDir())
	seedBox(t, storeRoot(), "talker", nil)
	logPath := filepath.Join(storeRoot(), "boxes", "talker", "log")
	if err := os.WriteFile(logPath, []byte("hallo welt\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(&apiServer{})
	defer srv.Close()

	resp, err := http.Get(srv.URL + "/v1.43/containers/talker/logs?stdout=1")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if ct := resp.Header.Get("Content-Type"); ct != "application/vnd.docker.raw-stream" {
		t.Errorf("content type = %q", ct)
	}
	body, _ := io.ReadAll(resp.Body)
	if len(body) < 9 {
		t.Fatalf("body too short: %q", body)
	}
	if body[0] != 1 {
		t.Errorf("stream byte = %d, want 1 (stdout)", body[0])
	}
	n := binary.BigEndian.Uint32(body[4:8])
	if int(n) != len(body)-8 {
		t.Errorf("frame header says %d bytes, body has %d", n, len(body)-8)
	}
	if string(body[8:]) != "hallo welt\n" {
		t.Errorf("payload = %q", body[8:])
	}
}

// What narwal does not serve is named, not answered with an empty 200.
func TestAPINamesWhatItDoesNotServe(t *testing.T) {
	srv := httptest.NewServer(&apiServer{})
	defer srv.Close()

	resp, err := http.Post(srv.URL+"/build", "application/json", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("status = %d, want 404", resp.StatusCode)
	}
	var e struct{ Message string }
	json.NewDecoder(resp.Body).Decode(&e)
	if !strings.Contains(e.Message, "/_ping") || !strings.Contains(e.Message, "does not serve") {
		t.Errorf("the refusal does not say what is served: %q", e.Message)
	}
}

// The handshake every SDK does first.
func TestAPIPingAndVersion(t *testing.T) {
	srv := httptest.NewServer(&apiServer{})
	defer srv.Close()

	resp, err := http.Get(srv.URL + "/_ping")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if string(body) != "OK" || resp.Header.Get("Api-Version") == "" {
		t.Errorf("ping -> %q, api-version %q", body, resp.Header.Get("Api-Version"))
	}

	resp2, err := http.Get(srv.URL + "/v1.43/version")
	if err != nil {
		t.Fatal(err)
	}
	defer resp2.Body.Close()
	var v map[string]any
	json.NewDecoder(resp2.Body).Decode(&v)
	if v["ApiVersion"] != apiVersion || v["Os"] != "linux" {
		t.Errorf("version doc: %+v", v)
	}
}
