//go:build linux

package narwal

import (
	"archive/tar"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// exec refuses what it cannot honour, before anything is stored.
func TestAPIExecRefusals(t *testing.T) {
	t.Setenv("NARWAL_ROOT", t.TempDir())
	seedBox(t, storeRoot(), "stopped", nil) // exited: no created marker
	srv := httptest.NewServer(&apiServer{})
	defer srv.Close()

	post := func(path, body string) int {
		resp, err := http.Post(srv.URL+path, "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	// A Tty is allowed now - the command gets a real terminal - so the only
	// refusal left for this request is the stopped box.
	if code := post("/containers/stopped/exec", `{"Cmd":["id"],"Tty":true}`); code != http.StatusConflict {
		t.Errorf("tty on a stopped box: %d, want 409", code)
	}
	if code := post("/containers/stopped/exec", `{"Cmd":[]}`); code != http.StatusBadRequest {
		t.Errorf("no cmd: %d, want 400", code)
	}
	if code := post("/containers/stopped/exec", `{"Cmd":["id"]}`); code != http.StatusConflict {
		t.Errorf("stopped box: %d, want 409", code)
	}
	if code := post("/exec/doesnotexist/start", `{}`); code != http.StatusNotFound {
		t.Errorf("unknown exec: %d, want 404", code)
	}
	if code := post("/exec/doesnotexist/json", `{}`); code != http.StatusNotFound {
		t.Errorf("unknown exec json: %d, want 404", code)
	}

	// A Tty that was not asked for at create time cannot be switched on at
	// start: the stream would change shape halfway through.
	own := &apiServer{execs: map[string]*apiExecSession{"e1": {ID: "e1", Box: "stopped"}}}
	ownSrv := httptest.NewServer(own)
	defer ownSrv.Close()
	resp, err := http.Post(ownSrv.URL+"/exec/e1/start", "application/json", strings.NewReader(`{"Tty":true,"Detach":true}`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("tty at start without tty at create: %d, want 400", resp.StatusCode)
	}
}

// A box has no stdin to attach: saying so is better than swallowing a tool's
// input.
func TestAPIAttachRefusesStdin(t *testing.T) {
	t.Setenv("NARWAL_ROOT", t.TempDir())
	seedBox(t, storeRoot(), "talker", nil)
	srv := httptest.NewServer(&apiServer{})
	defer srv.Close()

	resp, err := http.Post(srv.URL+"/containers/talker/attach?stream=1&stdin=1", "application/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("status %d, want 400", resp.StatusCode)
	}
	var e struct{ Message string }
	json.NewDecoder(resp.Body).Decode(&e)
	if !strings.Contains(e.Message, "stdin") {
		t.Errorf("the refusal does not name stdin: %q", e.Message)
	}
}

// The archive endpoint is a tar stream plus the stat header an SDK reads; the
// path never leaves the box.
func TestAPIArchiveOut(t *testing.T) {
	t.Setenv("NARWAL_ROOT", t.TempDir())
	seedBox(t, storeRoot(), "archive", nil)
	upper := filepath.Join(storeRoot(), "boxes", "archive", "upper")
	if err := os.MkdirAll(filepath.Join(upper, "tmp"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(upper, "tmp", "notiz.txt"), []byte("aus der box\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(&apiServer{})
	defer srv.Close()

	resp, err := http.Get(srv.URL + "/containers/archive/archive?path=/tmp/notiz.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d", resp.StatusCode)
	}
	raw, err := base64.StdEncoding.DecodeString(resp.Header.Get("X-Docker-Container-Path-Stat"))
	if err != nil {
		t.Fatalf("the stat header is not base64: %v", err)
	}
	var st struct {
		Name string `json:"name"`
		Size int64  `json:"size"`
	}
	json.Unmarshal(raw, &st)
	if st.Name != "notiz.txt" || st.Size != int64(len("aus der box\n")) {
		t.Errorf("stat header: %+v", st)
	}
	tr := tar.NewReader(resp.Body)
	hdr, err := tr.Next()
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(tr)
	if hdr.Name != "notiz.txt" || string(body) != "aus der box\n" {
		t.Errorf("tar entry %q with %q", hdr.Name, body)
	}

	// A path that climbs out of the box is refused, not resolved.
	resp2, err := http.Get(srv.URL + "/containers/archive/archive?path=/../../etc/passwd")
	if err != nil {
		t.Fatal(err)
	}
	resp2.Body.Close()
	if resp2.StatusCode == http.StatusOK {
		t.Error("a path leaving the box must not be served")
	}
}
