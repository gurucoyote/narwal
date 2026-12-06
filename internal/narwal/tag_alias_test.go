//go:build linux

package narwal

import (
	"os"
	"path/filepath"
	"testing"
)

// fixtureImage makes an unpacked image in the store, and a tag that points at it
// with nothing but an alias file - exactly what "narwal tag" writes.
func fixtureImage(t *testing.T, imageRef, tagRef string) (imageDirPath, tagDirPath string) {
	t.Helper()
	root := t.TempDir()
	t.Setenv("NARWAL_ROOT", root)
	img, err := parseRef(imageRef)
	if err != nil {
		t.Fatal(err)
	}
	imageDirPath = imageDir(img.key())
	if err := os.MkdirAll(filepath.Join(imageDirPath, "rootfs", "etc"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(imageDirPath, "image.json"), []byte(`{"config":{}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(imageDirPath, "rootfs", "etc", "alpine-release"), []byte("3.25.0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	tag, err := parseRef(tagRef)
	if err != nil {
		t.Fatal(err)
	}
	tagDirPath = imageDir(tag.key())
	if err := os.MkdirAll(tagDirPath, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tagDirPath, "alias"), []byte(img.key()+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return imageDirPath, tagDirPath
}

// A name made by "narwal tag" has to work wherever an image name works: cp, and
// build (which goes through imageForBuild).
func TestTagNameIsReadable(t *testing.T) {
	imageDirPath, _ := fixtureImage(t, "alpine:3.20", "mybase:latest")

	base, _, err := resolveSide("mybase:latest", "/etc/alpine-release", false)
	if err != nil {
		t.Fatalf("cp does not find the tag: %v", err)
	}
	if base != filepath.Join(imageDirPath, "rootfs") {
		t.Fatalf("cp resolved the tag to %q, want %q", base, imageDirPath)
	}
	if got, err := imageForBuild("mybase:latest", nil); err != nil || got != imageDirPath {
		t.Fatalf("build resolved the tag to %q (err %v), want %q", got, err, imageDirPath)
	}
}

// rmi on a tag removes the tag and leaves the image; rmi on the image removes it
// and the tags that point at it.
func TestRmiOnATagKeepsTheImage(t *testing.T) {
	imageDirPath, tagDirPath := fixtureImage(t, "alpine:3.20", "mybase:latest")

	if code := runRmi([]string{"mybase:latest"}, os.Stdout, os.Stderr); code != 0 {
		t.Fatalf("rmi on the tag returned %d", code)
	}
	if _, err := os.Stat(tagDirPath); err == nil {
		t.Fatal("the tag directory survived rmi")
	}
	if _, err := os.Stat(filepath.Join(imageDirPath, "image.json")); err != nil {
		t.Fatal("rmi on a tag removed the image itself")
	}
}

func TestRmiOnTheImageTakesItsTagsWithIt(t *testing.T) {
	imageDirPath, tagDirPath := fixtureImage(t, "alpine:3.20", "mybase:latest")

	if code := runRmi([]string{"alpine:3.20"}, os.Stdout, os.Stderr); code != 0 {
		t.Fatalf("rmi returned %d", code)
	}
	if _, err := os.Stat(imageDirPath); err == nil {
		t.Fatal("the image survived rmi")
	}
	if _, err := os.Stat(tagDirPath); err == nil {
		t.Fatal("a tag pointing at the removed image was left behind")
	}
}
