//go:build linux

package narwal

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A mount target is resolved inside the box the way the kernel will see it: an
// absolute symlink in the image is rooted at the box, never at the host's /.
// testcontainers' ryuk image carries /var/run -> /run, and narwal used to
// follow that onto the host: it created /run/docker.sock there and bound onto
// that file (measured 08.12.2026).
func TestResolveInRootKeepsAbsoluteSymlinksInTheBox(t *testing.T) {
	root := t.TempDir()
	for _, d := range []string{"var", "run"} {
		if err := os.MkdirAll(filepath.Join(root, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("/run", filepath.Join(root, "var", "run")); err != nil {
		t.Fatal(err)
	}
	got, err := resolveInRoot(root, "/var/run/docker.sock")
	if err != nil {
		t.Fatalf("resolveInRoot: %v", err)
	}
	if want := filepath.Join(root, "run", "docker.sock"); got != want {
		t.Errorf("resolved to %q, want %q (inside the box)", got, want)
	}
}

// A symlink that climbs above the box is an escape and is refused before
// anything is created.
func TestResolveInRootRefusesClimbingAboveTheRoot(t *testing.T) {
	root := t.TempDir()
	if err := os.Symlink("../..", filepath.Join(root, "weg")); err != nil {
		t.Fatal(err)
	}
	if got, err := resolveInRoot(root, "/weg/datei"); err == nil {
		t.Errorf("an escape was accepted: %q", got)
	}
}

// A symlink loop ends in an error instead of a walk that never stops.
func TestResolveInRootStopsOnASymlinkLoop(t *testing.T) {
	root := t.TempDir()
	if err := os.Symlink("b", filepath.Join(root, "a")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("a", filepath.Join(root, "b")); err != nil {
		t.Fatal(err)
	}
	if got, err := resolveInRoot(root, "/a/x"); err == nil {
		t.Errorf("a loop was accepted: %q", got)
	}
}

// Build and copy keep their stricter rule: a destination that resolves outside
// the rootfs is refused, not reinterpreted. Only a mount target follows the
// symlinks the box itself would follow.
func TestPathInsideStaysStrict(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "var"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/run", filepath.Join(root, "var", "run")); err != nil {
		t.Fatal(err)
	}
	if got, err := pathInside(root, "/var/run/docker.sock"); err == nil ||
		!strings.Contains(err.Error(), "leaves the root") {
		t.Errorf("pathInside accepted a symlinked destination: %q (%v)", got, err)
	}
	full, err := pathInside(root, "/etc/hosts")
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(root, "etc", "hosts"); full != want {
		t.Errorf("pathInside = %q, want %q", full, want)
	}
}
