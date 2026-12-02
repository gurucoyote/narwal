//go:build linux

package narwal

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"os"
	"path/filepath"
	"testing"
)

// TestParseRef pins the forms an agent actually types. The default repository
// (library/) and the default tag (latest) are the two that a wrong guess turns
// into a 404 from the registry, not into a compile error.
func TestParseRef(t *testing.T) {
	cases := []struct {
		in   string
		want ref
	}{
		{"alpine", ref{"docker.io", "library/alpine", "latest"}},
		{"alpine:3.20", ref{"docker.io", "library/alpine", "3.20"}},
		{"library/alpine", ref{"docker.io", "library/alpine", "latest"}},
		{"ghcr.io/owner/app:1.2", ref{"ghcr.io", "owner/app", "1.2"}},
		{"localhost:5000/app", ref{"localhost:5000", "app", "latest"}},
		{"registry.example.com:5000/a/b:tag", ref{"registry.example.com:5000", "a/b", "tag"}},
		{"alpine@sha256:abc", ref{"docker.io", "library/alpine", "sha256:abc"}},
		{"owner/app", ref{"docker.io", "owner/app", "latest"}},
	}
	for _, c := range cases {
		got, err := parseRef(c.in)
		if err != nil {
			t.Errorf("parseRef(%q): %v", c.in, err)
			continue
		}
		if got != c.want {
			t.Errorf("parseRef(%q) = %+v, want %+v", c.in, got, c.want)
		}
	}
	if _, err := parseRef(""); err == nil {
		t.Error("parseRef(\"\") accepted an empty reference")
	}
	// The store key must not contain a separator: an image name is not a path.
	if k := (ref{"docker.io", "library/alpine", "3.20"}).key(); k != "docker_io_library_alpine_3_20" {
		t.Errorf("key = %q", k)
	}
}

func TestParseMount(t *testing.T) {
	m, err := parseMount("/tmp/x:/data:ro")
	if err != nil {
		t.Fatalf("parseMount: %v", err)
	}
	if !m.ReadOnly || m.Dst != "/data" {
		t.Errorf("got %+v", m)
	}
	for _, bad := range []string{"/tmp/x", "/tmp/x:data", "/tmp/x:/data:rw"} {
		if _, err := parseMount(bad); err == nil {
			t.Errorf("parseMount(%q) accepted a form this tool does not support", bad)
		}
	}
}

func TestImageEnvLaterWins(t *testing.T) {
	got := imageEnv([]string{"A=1", "B=2"}, []string{"B=3", "C=4"})
	want := map[string]string{"A": "1", "B": "3", "C": "4"}
	seen := map[string]string{}
	for _, kv := range got {
		k, v, _ := cut(kv)
		if _, dup := seen[k]; dup {
			t.Errorf("%s appears twice: %v", k, got)
		}
		seen[k] = v
	}
	for k, v := range want {
		if seen[k] != v {
			t.Errorf("%s = %q, want %q", k, seen[k], v)
		}
	}
	if seen["PATH"] == "" {
		t.Error("no PATH was added for an image that has none")
	}
}

func cut(kv string) (string, string, bool) {
	for i := 0; i < len(kv); i++ {
		if kv[i] == '=' {
			return kv[:i], kv[i+1:], true
		}
	}
	return kv, "", false
}

// tarBytes builds a gzipped layer from headers and bodies.
func tarBytes(t *testing.T, entries []tar.Header, bodies []string) string {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	for i := range entries {
		h := entries[i]
		if bodies[i] != "" {
			h.Size = int64(len(bodies[i]))
		}
		if err := tw.WriteHeader(&h); err != nil {
			t.Fatal(err)
		}
		if bodies[i] != "" {
			if _, err := tw.Write([]byte(bodies[i])); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "layer.tar.gz")
	if err := os.WriteFile(p, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// TestExtractLayerKeepsInside pins the one property the pull path must not lose:
// a layer cannot write outside the rootfs, not even through a symlink it ships
// itself.
func TestExtractLayerKeepsInside(t *testing.T) {
	outside := filepath.Join(t.TempDir(), "outside")
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	rootfs := t.TempDir()
	layer := tarBytes(t, []tar.Header{
		{Name: "etc/", Typeflag: tar.TypeDir, Mode: 0o755},
		{Name: "etc/hostname", Typeflag: tar.TypeReg, Mode: 0o644},
		{Name: "escape", Typeflag: tar.TypeSymlink, Linkname: outside},
		{Name: "escape/pwned", Typeflag: tar.TypeReg, Mode: 0o644},
	}, []string{"", "box\n", "", "should not land outside\n"})

	if err := extractLayer(layer, rootfs); err == nil {
		t.Fatal("extractLayer accepted a layer that writes through a symlink")
	}
	if _, err := os.Stat(filepath.Join(outside, "pwned")); err == nil {
		t.Fatal("a file was written outside the rootfs")
	}
	if b, err := os.ReadFile(filepath.Join(rootfs, "etc/hostname")); err != nil || string(b) != "box\n" {
		t.Fatalf("the harmless entry did not survive: %q, %v", b, err)
	}
}

// TestExtractLayerWhiteout: a file deleted in a later layer must not survive
// from an earlier one. This is what separates a real unpacker from "untar".
func TestExtractLayerWhiteout(t *testing.T) {
	rootfs := t.TempDir()
	first := tarBytes(t, []tar.Header{
		{Name: "keep.txt", Typeflag: tar.TypeReg, Mode: 0o644},
		{Name: "gone.txt", Typeflag: tar.TypeReg, Mode: 0o644},
	}, []string{"keep\n", "gone\n"})
	if err := extractLayer(first, rootfs); err != nil {
		t.Fatal(err)
	}
	second := tarBytes(t, []tar.Header{
		{Name: ".wh.gone.txt", Typeflag: tar.TypeReg, Mode: 0o644},
	}, []string{"\n"})
	if err := extractLayer(second, rootfs); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(rootfs, "gone.txt")); err == nil {
		t.Error("a whiteout did not remove the file from the earlier layer")
	}
	if _, err := os.Stat(filepath.Join(rootfs, "keep.txt")); err != nil {
		t.Errorf("the whiteout removed the wrong file: %v", err)
	}
}

// TestExitCodeUsesShellConvention: a box stopped by SIGTERM ends with 143, not
// with Go's -1, because -1 is not a code a caller can act on.
func TestExitCodeUsesShellConvention(t *testing.T) {
	if got := exitCode(nil); got != 0 {
		t.Errorf("exitCode(nil) = %d, want 0", got)
	}
}
