//go:build linux

package narwal

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A bare "80" in compose.yaml used to be passed on as ":80", which is not a
// port spec: refuse it and say how to write it instead.
func TestComposePortsNeedAHostPort(t *testing.T) {
	_, err := composePublishPorts([]string{"80"})
	if err == nil {
		t.Fatal("a port without a host port was accepted")
	}
	if !strings.Contains(err.Error(), "HOST:BOX") {
		t.Fatalf("the refusal does not show the form to write: %v", err)
	}
	got, err := composePublishPorts([]string{"8080:80", "5432:5432/tcp"})
	if err != nil {
		t.Fatalf("ordinary ports were refused: %v", err)
	}
	if len(got) != 2 || got[0] != "8080:80" {
		t.Fatalf("composePublishPorts = %v", got)
	}
}

// A read from a stopped box looks in its own layer first and in the image it ran
// on second: upper/ exists for every box, so returning it alone hid every file
// the box never wrote.
func TestCpReadFallsBackToTheImage(t *testing.T) {
	root := t.TempDir()
	t.Setenv("NARWAL_ROOT", root)

	// The image the box ran on has /etc/alpine-release.
	imgRoot := filepath.Join(root, "images", "docker_io_library_alpine_latest", "rootfs", "etc")
	if err := os.MkdirAll(imgRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(imgRoot, "alpine-release"), []byte("3.25.0\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// The box ended, with an empty writable layer.
	dir := filepath.Join(root, "boxes", "stopped")
	if err := os.MkdirAll(filepath.Join(dir, "upper", "etc"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "upper", "etc", "own"), []byte("written\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := writeBoxState(dir, boxState{Name: "stopped", ID: "s", PID: 999999, Image: "alpine:latest"}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "exit"), []byte("0\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	base, ok, err := resolveSide("stopped", "/etc/alpine-release", false)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(base, "images") || ok {
		t.Fatalf("a file that only the image has resolved to %q (writable %v)", base, ok)
	}
	base, _, err = resolveSide("stopped", "/etc/own", false)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(base, "upper") {
		t.Fatalf("a file the box wrote resolved to %q, want its upper layer", base)
	}
}

// Pulling over http is for the host itself, not for a name that starts with
// "localhost".
func TestRegistryUsesHTTPOnlyForTheHostItself(t *testing.T) {
	cases := []struct {
		endpoint string
		http     bool
	}{
		{"localhost", true},
		{"localhost:5000", true},
		{"127.0.0.1:5000", true},
		{"[::1]:5000", true},
		{"localhost.evil.com", false},
		{"127.0.0.1.evil.com", false},
		{"docker.io", false},
	}
	for _, c := range cases {
		if got := isLoopbackEndpoint(c.endpoint); got != c.http {
			t.Errorf("isLoopbackEndpoint(%q) = %v, want %v", c.endpoint, got, c.http)
		}
	}
}
