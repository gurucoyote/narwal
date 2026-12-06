//go:build linux

package narwal

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"
)

// A ":ro" bind mount of a directory has to be read-only in the box. Before the
// fix, bindInto mounted the directory with MS_BIND|MS_REC only and quietly
// dropped the flag, so the box wrote to the host.
func TestBindDirReadOnlyIsEnforced(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("mounting needs root")
	}
	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "a"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	newroot := t.TempDir()
	dst := filepath.Join(newroot, "mnt")
	if err := bindInto(newroot, mountSpec{Src: src, Dst: "/mnt", ReadOnly: true}); err != nil {
		t.Fatalf("bindInto: %v", err)
	}
	defer unix.Unmount(dst, unix.MNT_DETACH)

	if err := os.WriteFile(filepath.Join(dst, "neu"), []byte("x"), 0o644); err == nil {
		t.Fatal("the read-only mount accepted a write")
	} else if !errors.Is(err, syscall.EROFS) {
		t.Fatalf("write failed with %v, want EROFS", err)
	}
	if _, err := os.Stat(filepath.Join(src, "neu")); err == nil {
		t.Fatal("a file appeared in the host directory")
	}
}

// Same for a writable mount: it must stay writable, or the fix would be a
// blanket "everything is read-only".
func TestBindDirWritableStaysWritable(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("mounting needs root")
	}
	src := t.TempDir()
	newroot := t.TempDir()
	dst := filepath.Join(newroot, "mnt")
	if err := bindInto(newroot, mountSpec{Src: src, Dst: "/mnt"}); err != nil {
		t.Fatalf("bindInto: %v", err)
	}
	defer unix.Unmount(dst, unix.MNT_DETACH)
	if err := os.WriteFile(filepath.Join(dst, "neu"), []byte("x"), 0o644); err != nil {
		t.Fatalf("a writable mount refused a write: %v", err)
	}
}

// A compose volume has the same shape as -v, but its relative source is the
// compose file's directory and the target must stay "/data", not "/data:ro".
func TestComposeMountsKeepReadOnlyAndBase(t *testing.T) {
	base := t.TempDir()
	ms, err := composeMounts([]string{"./data:/data:ro", "/abs/logs:/logs"}, base)
	if err != nil {
		t.Fatal(err)
	}
	if len(ms) != 2 {
		t.Fatalf("got %d mounts, want 2", len(ms))
	}
	if want := filepath.Join(base, "data"); ms[0].Src != want {
		t.Fatalf("first source is %q, want %q", ms[0].Src, want)
	}
	if ms[0].Dst != "/data" || !ms[0].ReadOnly {
		t.Fatalf("first mount is %+v, want /data read-only", ms[0])
	}
	if ms[1].ReadOnly || ms[1].Src != "/abs/logs" {
		t.Fatalf("second mount is %+v, want /abs/logs writable", ms[1])
	}
	if _, err := composeMounts([]string{"data:/data:rw"}, base); err == nil {
		t.Fatal("a third field other than ro was accepted")
	}
}
