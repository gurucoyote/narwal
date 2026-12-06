//go:build linux

package narwal

import (
	"os"
	"path/filepath"
	"testing"
)

// A failed refresh must not destroy the image it was replacing: the new tree is
// built beside the old one and only swapped in when it is complete.
func TestSwapInReplacesTheOldImage(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "image")
	stage := dir + ".incoming"
	if err := os.MkdirAll(filepath.Join(dir, "rootfs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "ref"), []byte("old\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(stage, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stage, "ref"), []byte("new\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := swapIn(stage, dir); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(dir, "ref"))
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != "new\n" {
		t.Fatalf("after the swap the image says %q, want \"new\"", b)
	}
	if _, err := os.Stat(stage); err == nil {
		t.Fatal("the staging directory is still there")
	}
	if _, err := os.Stat(dir + ".old"); err == nil {
		t.Fatal("the old image was left as .old")
	}
}

func TestSwapInWithoutAnOldImage(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "image")
	stage := dir + ".incoming"
	if err := os.MkdirAll(stage, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stage, "ref"), []byte("new\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := swapIn(stage, dir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "ref")); err != nil {
		t.Fatal(err)
	}
}

// rm is the command for a leftover directory; it must not refuse one that has
// no state, because that is exactly the case it exists for.
func TestRmTakesAwayALeftoverDirectory(t *testing.T) {
	root := t.TempDir()
	t.Setenv("NARWAL_ROOT", root)
	dir := filepath.Join(root, "boxes", "leftover")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if code := runStop([]string{"leftover"}, os.Stdout, os.Stderr, true); code != 0 {
		t.Fatalf("rm on a leftover directory returned %d", code)
	}
	if _, err := os.Stat(dir); err == nil {
		t.Fatal("the leftover directory survived rm")
	}
}

// stop on a leftover directory has nothing to signal, and the message says so.
func TestStopOnALeftoverDirectoryDoesNotRemoveIt(t *testing.T) {
	root := t.TempDir()
	t.Setenv("NARWAL_ROOT", root)
	dir := filepath.Join(root, "boxes", "leftover2")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if code := runStop([]string{"leftover2"}, os.Stdout, os.Stderr, false); code != 1 {
		t.Fatalf("stop on a leftover directory returned %d, want 1", code)
	}
	if _, err := os.Stat(dir); err != nil {
		t.Fatal("stop removed a directory it does not own")
	}
}

// docker's flags must not be read as box names, and only names are removed.
func TestRmTakesDockerFlags(t *testing.T) {
	root := t.TempDir()
	t.Setenv("NARWAL_ROOT", root)
	for _, name := range []string{"a", "b"} {
		if err := os.MkdirAll(filepath.Join(root, "boxes", name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if code := runStop([]string{"-f", "a"}, os.Stdout, os.Stderr, true); code != 0 {
		t.Fatalf("rm -f a returned %d", code)
	}
	if code := runStop([]string{"b", "--volumes"}, os.Stdout, os.Stderr, true); code != 0 {
		t.Fatalf("rm b --volumes returned %d", code)
	}
	for _, name := range []string{"a", "b"} {
		if _, err := os.Stat(filepath.Join(root, "boxes", name)); err == nil {
			t.Fatalf("box %q survived", name)
		}
	}
	if code := runStop([]string{"-f"}, os.Stdout, os.Stderr, true); code != 2 {
		t.Fatalf("rm without a name returned %d, want 2", code)
	}
	if code := runStop([]string{"--bad"}, os.Stdout, os.Stderr, true); code != 2 {
		t.Fatalf("rm --bad returned %d, want 2", code)
	}
}
