//go:build linux

package narwal

import (
	"archive/tar"
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// An image, a docker save archive and a cp stream all carry names that the
// sender chose. None of them may reach a path outside the directory the
// unpacker was given - not by "..", and not by a symlink the archive shipped
// itself and then wrote through.

func tarStream(t *testing.T, entries func(*tar.Writer)) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	entries(tw)
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func outsideWithFile(t *testing.T) (outside, keep string) {
	t.Helper()
	outside = t.TempDir()
	keep = filepath.Join(outside, "keep")
	if err := os.WriteFile(keep, []byte("host data"), 0o644); err != nil {
		t.Fatal(err)
	}
	return outside, keep
}

func TestWriteEntryOpaqueWhiteoutDoesNotFollowSymlink(t *testing.T) {
	rootfs := t.TempDir()
	outside, keep := outsideWithFile(t)
	if err := os.Symlink(outside, filepath.Join(rootfs, "a")); err != nil {
		t.Fatal(err)
	}
	hdr := &tar.Header{Name: "a/.wh..wh..opq", Typeflag: tar.TypeDir, Mode: 0o755}
	if err := writeEntry(rootfs, hdr, bytes.NewReader(nil)); err == nil {
		t.Fatal("writeEntry cleared a directory through a symlink; want an error")
	}
	if _, err := os.Stat(keep); err != nil {
		t.Fatalf("the whiteout removed a file outside the rootfs: %v", err)
	}
}

func TestWriteEntryDirDoesNotFollowSymlink(t *testing.T) {
	rootfs := t.TempDir()
	outside, _ := outsideWithFile(t)
	if err := os.Symlink(outside, filepath.Join(rootfs, "a")); err != nil {
		t.Fatal(err)
	}
	hdr := &tar.Header{Name: "a/b", Typeflag: tar.TypeDir, Mode: 0o755}
	if err := writeEntry(rootfs, hdr, bytes.NewReader(nil)); err == nil {
		t.Fatal("writeEntry made a directory through a symlink; want an error")
	}
	if _, err := os.Stat(filepath.Join(outside, "b")); err == nil {
		t.Fatal("a directory appeared outside the rootfs")
	}
}

func TestUntarAllRejectsSymlinkEscape(t *testing.T) {
	dir := t.TempDir()
	outside, _ := outsideWithFile(t)
	blob := tarStream(t, func(tw *tar.Writer) {
		tw.WriteHeader(&tar.Header{Name: "a", Typeflag: tar.TypeSymlink, Linkname: outside, Mode: 0o777})
		tw.WriteHeader(&tar.Header{Name: "a/pwn", Typeflag: tar.TypeReg, Mode: 0o644, Size: 5})
		tw.Write([]byte("owned"))
	})
	if err := untarAll(bytes.NewReader(blob), dir); err == nil {
		t.Fatal("untarAll wrote through a symlink; want an error")
	}
	if _, err := os.Stat(filepath.Join(outside, "pwn")); err == nil {
		t.Fatal("a file appeared outside the unpack directory")
	}
}

func TestTarInRejectsSymlinkEscape(t *testing.T) {
	dir := t.TempDir()
	outside, _ := outsideWithFile(t)
	blob := tarStream(t, func(tw *tar.Writer) {
		tw.WriteHeader(&tar.Header{Name: "a", Typeflag: tar.TypeSymlink, Linkname: outside, Mode: 0o777})
		tw.WriteHeader(&tar.Header{Name: "a/pwn", Typeflag: tar.TypeReg, Mode: 0o644, Size: 5})
		tw.Write([]byte("owned"))
	})
	if err := tarIn(bytes.NewReader(blob), dir); err == nil {
		t.Fatal("tarIn wrote through a symlink; want an error")
	}
	if _, err := os.Stat(filepath.Join(outside, "pwn")); err == nil {
		t.Fatal("a file appeared outside the destination")
	}
}

// The config and layer names inside an archive are sender-controlled too.
func TestReadDockerSaveRejectsEscapingConfig(t *testing.T) {
	base := t.TempDir()
	dir := filepath.Join(base, "unpacked")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	secret := filepath.Join(base, "secret")
	if err := os.WriteFile(secret, []byte(`{"id":"hidden"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	man := []dockerManifest{{Config: "../secret", RepoTags: []string{"evil:1"}}}
	b, _ := json.Marshal(man)
	if err := os.WriteFile(filepath.Join(dir, "manifest.json"), b, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := readDockerSave(dir); err == nil {
		t.Fatal("readDockerSave read a config outside the archive; want an error")
	}
}

func TestReadDockerSaveRejectsEscapingLayer(t *testing.T) {
	base := t.TempDir()
	dir := filepath.Join(base, "unpacked")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "cfg.json"), []byte(`{}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(base, "layer.tar"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	man := []dockerManifest{{Config: "cfg.json", Layers: []string{"../layer.tar"}}}
	b, _ := json.Marshal(man)
	if err := os.WriteFile(filepath.Join(dir, "manifest.json"), b, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := readDockerSave(dir); err == nil {
		t.Fatal("readDockerSave accepted a layer outside the archive; want an error")
	}
}

func TestReadOCIArchiveRejectsEscapingDigest(t *testing.T) {
	base := t.TempDir()
	dir := filepath.Join(base, "unpacked")
	if err := os.MkdirAll(filepath.Join(dir, "blobs", "sha256"), 0o755); err != nil {
		t.Fatal(err)
	}
	hexid := strings.Repeat("a", 64)
	if err := os.WriteFile(filepath.Join(dir, "blobs", "sha256", hexid), []byte(`{"architecture":"amd64"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	// The manifest sits one level above the unpacked archive, where a digest
	// with ".." in it points once the blob path is joined.
	man := map[string]any{"schemaVersion": 2, "config": map[string]any{"digest": "sha256:" + hexid}, "layers": []any{}}
	mb, _ := json.Marshal(man)
	if err := os.WriteFile(filepath.Join(base, "secret-manifest.json"), mb, 0o644); err != nil {
		t.Fatal(err)
	}
	idx := map[string]any{"schemaVersion": 2, "manifests": []any{
		map[string]any{"mediaType": "application/vnd.oci.image.manifest.v1+json", "digest": "sha256:../../../secret-manifest.json"},
	}}
	b, _ := json.Marshal(idx)
	if err := os.WriteFile(filepath.Join(dir, "index.json"), b, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := readOCIArchive(dir); err == nil {
		t.Fatal("readOCIArchive followed a digest that leaves the archive; want an error")
	}
}
