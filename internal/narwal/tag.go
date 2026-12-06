//go:build linux

package narwal

import (
	"fmt"
	"os"
	"path/filepath"
)

// runTag is "narwal tag": offer an image under a second name.
//
// The image data is kept once. The new name gets its own directory holding an
// "alias" file that points at the key of the real one, plus the reference as
// typed. Every reader resolves that alias (imageDirResolved), so a tag costs a
// few dozen bytes instead of a second copy of the tree.
func runTag(args []string, stdout, stderr *os.File) int {
	if !onlyWords("tag", args, stderr) {
		return 2
	}
	if len(args) != 2 {
		fmt.Fprintln(stderr, "narwal tag: usage: narwal tag SOURCE TARGET")
		return 2
	}
	src, err := parseRef(args[0])
	if err != nil {
		fmt.Fprintf(stderr, "narwal tag: %v\n", err)
		return 1
	}
	dst, err := parseRef(args[1])
	if err != nil {
		fmt.Fprintf(stderr, "narwal tag: %v\n", err)
		return 1
	}
	srcDir := imageDirResolved(src.key())
	if !fileExists(filepath.Join(srcDir, "image.json")) {
		fmt.Fprintf(stderr, "narwal tag: no image %q in the store\n", args[0])
		return 1
	}
	if src.key() == dst.key() {
		return 0
	}
	dir := imageDir(dst.key())
	if err := os.MkdirAll(dir, 0o755); err != nil {
		fmt.Fprintf(stderr, "narwal tag: %v\n", err)
		return 1
	}
	// Point at the resolved key, not at another alias: a chain would be one
	// broken link away from an image that cannot be found.
	if err := os.WriteFile(filepath.Join(dir, "alias"), []byte(filepath.Base(srcDir)+"\n"), 0o644); err != nil {
		fmt.Fprintf(stderr, "narwal tag: %v\n", err)
		return 1
	}
	if err := os.WriteFile(filepath.Join(dir, "ref"), []byte(args[1]+"\n"), 0o644); err != nil {
		fmt.Fprintf(stderr, "narwal tag: %v\n", err)
		return 1
	}
	return 0
}
