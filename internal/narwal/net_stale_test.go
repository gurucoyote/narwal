//go:build linux

package narwal

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// A detached box's parent exits right after the box starts, so no process is
// left to give its address back. The next command that looks must reclaim it -
// otherwise the address and the host veth stay behind for good.

func writeNetFixture(t *testing.T, root string, boxes map[string]string) {
	t.Helper()
	dir := filepath.Join(root, "net")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	c := netConfig{Name: "default", Bridge: "nwdefault", Subnet: "10.9.0.0/24", Gateway: "10.9.0.1", Boxes: boxes}
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "default.json"), b, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestPruneStaleFreesBoxesThatAreGone(t *testing.T) {
	root := t.TempDir()
	t.Setenv("NARWAL_ROOT", root)
	writeNetFixture(t, root, map[string]string{"gone": "10.9.0.2", "ended": "10.9.0.3"})

	// "gone" has no directory at all; "ended" wrote its exit code.
	ended := filepath.Join(root, "boxes", "ended")
	if err := os.MkdirAll(ended, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := writeBoxState(ended, boxState{Name: "ended", ID: "x", PID: os.Getpid()}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ended, "exit"), []byte("0\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	if n := reconcileNet("default"); n != 2 {
		t.Fatalf("reconcileNet freed %d addresses, want 2", n)
	}
	c, err := loadNetConfig("default")
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Boxes) != 0 {
		t.Fatalf("the config still holds %v", c.Boxes)
	}
}

// A box that still runs must keep its address: pruning may not steal it.
func TestPruneStaleKeepsRunningBox(t *testing.T) {
	root := t.TempDir()
	t.Setenv("NARWAL_ROOT", root)
	dir := filepath.Join(root, "boxes", "alive")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	// The box's init carries its own directory in argv; this helper does the
	// same, and a loop keeps the shell from exec'ing itself away.
	cmd := exec.Command("sh", "-c", "while :; do sleep 1; done", dir)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cmd.Process.Kill()
		cmd.Wait()
	})
	if !boxIsProcess(cmd.Process.Pid, dir) {
		t.Skip("the helper does not carry the box directory in argv on this system")
	}
	if err := writeBoxState(dir, boxState{Name: "alive", ID: "y", PID: cmd.Process.Pid}); err != nil {
		t.Fatal(err)
	}
	writeNetFixture(t, root, map[string]string{"alive": "10.9.0.4"})

	if n := reconcileNet("default"); n != 0 {
		t.Fatalf("reconcileNet freed %d addresses of a running box", n)
	}
	c, err := loadNetConfig("default")
	if err != nil {
		t.Fatal(err)
	}
	if c.Boxes["alive"] != "10.9.0.4" {
		t.Fatalf("the running box lost its address: %v", c.Boxes)
	}
}

func TestBoxStillRunningNeedsState(t *testing.T) {
	root := t.TempDir()
	t.Setenv("NARWAL_ROOT", root)
	// No directory: no box.
	if boxStillRunning("nothing") {
		t.Fatal("a box without a directory counts as running")
	}
	// A directory without state: a crash, not a box.
	dir := filepath.Join(root, "boxes", "broken")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if boxStillRunning("broken") {
		t.Fatal("a box without status.json counts as running")
	}
}
