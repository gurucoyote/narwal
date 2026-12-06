//go:build linux

package narwal

import (
	"os"
	"path/filepath"
	"testing"
)

// COPY and ADD take two names a Dockerfile author chose. Neither the source
// nor the destination may leave the context or the new rootfs, and ADD obeys
// .dockerignore like COPY does.

func writeTree(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, body := range files {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestCopyRejectsDestinationOutsideRootfs(t *testing.T) {
	ctx := writeTree(t, map[string]string{"a.txt": "hello"})
	base := t.TempDir()
	rootfs := filepath.Join(base, "rootfs")
	if err := os.MkdirAll(rootfs, 0o755); err != nil {
		t.Fatal(err)
	}
	// The control: a normal destination still works.
	if _, err := doCopy("a.txt /tmp", ctx, rootfs, map[string]*stage{}, &ignoreList{}); err != nil {
		t.Fatalf("doCopy refused a normal destination: %v", err)
	}
	if _, err := doCopy("a.txt ../../../pwn.txt", ctx, rootfs, map[string]*stage{}, &ignoreList{}); err == nil {
		t.Fatal("doCopy accepted a destination that leaves the rootfs")
	}
	if _, err := os.Stat(filepath.Join(base, "..", "pwn.txt")); err == nil {
		t.Fatal("a file appeared outside the rootfs")
	}
}

func TestAddRejectsDestinationOutsideRootfs(t *testing.T) {
	ctx := writeTree(t, map[string]string{"a.txt": "hello"})
	base := t.TempDir()
	rootfs := filepath.Join(base, "rootfs")
	if err := os.MkdirAll(rootfs, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := doAdd("a.txt ../../../pwn-add.txt", ctx, rootfs, map[string]*stage{}, &ignoreList{}, os.Stdout); err == nil {
		t.Fatal("doAdd accepted a destination that leaves the rootfs")
	}
	if _, err := os.Stat(filepath.Join(base, "..", "pwn-add.txt")); err == nil {
		t.Fatal("a file appeared outside the rootfs")
	}
}

func TestAddRejectsSourceOutsideContext(t *testing.T) {
	ctx := writeTree(t, map[string]string{"a.txt": "hello"})
	// A file next to the context, not inside it: the old code copied it in.
	secret := filepath.Join(filepath.Dir(ctx), "secret-outside.txt")
	if err := os.WriteFile(secret, []byte("host data"), 0o644); err != nil {
		t.Fatal(err)
	}
	defer os.Remove(secret)
	rootfs := t.TempDir()
	if _, err := doAdd("../secret-outside.txt /out/", ctx, rootfs, map[string]*stage{}, &ignoreList{}, os.Stdout); err == nil {
		t.Fatal("doAdd read a source outside the build context")
	}
	if _, err := os.Stat(filepath.Join(rootfs, "out", "secret-outside.txt")); err == nil {
		t.Fatal("a file from outside the context landed in the image")
	}
}

func TestAddHonoursDockerignore(t *testing.T) {
	ctx := writeTree(t, map[string]string{"secret.txt": "x", ".dockerignore": "secret.txt\n"})
	ig, err := loadDockerignore(ctx)
	if err != nil {
		t.Fatal(err)
	}
	rootfs := t.TempDir()
	if _, err := doAdd("secret.txt /out/", ctx, rootfs, map[string]*stage{}, ig, os.Stdout); err == nil {
		t.Fatal("doAdd added a file the .dockerignore excludes")
	}
}

// setupRoot creates /etc/hosts and /etc/resolv.conf before the pivot. If the
// image ships "etc" as a symlink to a host directory, those writes must not
// follow it.
func TestEnsureFileInsideRefusesSymlinkedParent(t *testing.T) {
	outside := t.TempDir()
	rootfs := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(rootfs, "etc")); err != nil {
		t.Fatal(err)
	}
	if err := ensureFile(rootfs, "etc/hosts"); err == nil {
		t.Fatal("ensureFile wrote through a symlinked /etc")
	}
	if _, err := os.Stat(filepath.Join(outside, "hosts")); err == nil {
		t.Fatal("a file appeared in the host directory")
	}
}

func TestEnsureDirInsideRefusesSymlinkedParent(t *testing.T) {
	outside := t.TempDir()
	rootfs := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(rootfs, "dev")); err != nil {
		t.Fatal(err)
	}
	if err := ensureDir(rootfs, "dev/pts", 0o755); err == nil {
		t.Fatal("ensureDir created a directory through a symlink")
	}
	if _, err := os.Stat(filepath.Join(outside, "pts")); err == nil {
		t.Fatal("a directory appeared outside the rootfs")
	}
}
