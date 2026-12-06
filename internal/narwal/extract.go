//go:build linux

package narwal

import (
	"archive/tar"
	"bufio"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// extractLayer unpacks one layer tarball into rootfs.
//
// Two rules carry the security of the whole pull path:
//   - nothing is written outside rootfs, and that is checked against the
//     resolved parent, not against the name in the tar header (a layer can ship
//     a symlink and then write through it);
//   - whiteouts are honoured, because an image is a stack of layers and a file
//     deleted in a later layer must not survive from an earlier one.
func extractLayer(tarPath, rootfs string) error {
	f, err := os.Open(tarPath)
	if err != nil {
		return err
	}
	defer f.Close()

	var r io.Reader
	br := bufio.NewReaderSize(f, 1<<20)
	head, err := br.Peek(2)
	if err != nil {
		return fmt.Errorf("layer is not readable: %w", err)
	}
	if head[0] == 0x1f && head[1] == 0x8b {
		zr, err := gzip.NewReader(br)
		if err != nil {
			return err
		}
		defer zr.Close()
		r = zr
	} else {
		r = br
	}

	tr := tar.NewReader(r)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		if err := writeEntry(rootfs, hdr, tr); err != nil {
			return fmt.Errorf("%s: %w", hdr.Name, err)
		}
	}
}

func writeEntry(rootfs string, hdr *tar.Header, body io.Reader) error {
	name := strings.TrimPrefix(path.Clean("/"+hdr.Name), "/")
	if name == "" || name == "." {
		return nil
	}
	base := path.Base(name)
	dir := path.Dir(name)

	// Whiteouts remove what an earlier layer put there. The directory they name
	// can be a symlink an earlier layer shipped (measured: "a -> /tmp/x" plus
	// "a/.wh..wh..opq" emptied /tmp/x), so the check comes before the delete.
	if base == ".wh..wh..opq" {
		victimDir := filepath.Join(rootfs, filepath.FromSlash(dir))
		if !insideRoot(rootfs, victimDir) {
			return fmt.Errorf("opaque whiteout escapes the rootfs")
		}
		return clearDir(victimDir)
	}
	if strings.HasPrefix(base, ".wh.") {
		victim := filepath.Join(rootfs, filepath.FromSlash(dir), strings.TrimPrefix(base, ".wh."))
		if !insideRoot(rootfs, filepath.Dir(victim)) {
			return fmt.Errorf("whiteout escapes the rootfs")
		}
		return os.RemoveAll(victim)
	}

	target := filepath.Join(rootfs, filepath.FromSlash(name))
	// The check has to come before MkdirAll: creating the directory is itself a
	// write, and it follows a symlink an earlier layer planted.
	if !insideRoot(rootfs, filepath.Dir(target)) {
		return fmt.Errorf("path escapes the rootfs")
	}
	if hdr.Typeflag == tar.TypeDir {
		return os.MkdirAll(target, os.FileMode(hdr.Mode)&os.ModePerm|0o700)
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return err
	}

	switch hdr.Typeflag {
	case tar.TypeReg:
		if err := os.RemoveAll(target); err != nil {
			return err
		}
		f, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, os.FileMode(hdr.Mode)&os.ModePerm|0o600)
		if err != nil {
			return err
		}
		if _, err := io.Copy(f, body); err != nil {
			f.Close()
			return err
		}
		if err := f.Close(); err != nil {
			return err
		}
		return os.Chmod(target, os.FileMode(hdr.Mode)&os.ModePerm)
	case tar.TypeSymlink:
		os.RemoveAll(target)
		return os.Symlink(hdr.Linkname, target)
	case tar.TypeLink:
		src := filepath.Join(rootfs, filepath.FromSlash(strings.TrimPrefix(path.Clean("/"+hdr.Linkname), "/")))
		if !insideRoot(rootfs, filepath.Dir(src)) {
			return fmt.Errorf("hard link escapes the rootfs")
		}
		os.RemoveAll(target)
		return os.Link(src, target)
	case tar.TypeChar, tar.TypeBlock, tar.TypeFifo:
		// Device nodes are recreated at start time for the few that matter
		// (/dev/null and friends); shipping them from an image would need
		// privileges the unpacker may not have.
		return nil
	default:
		return nil
	}
}

func clearDir(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	for _, e := range entries {
		if err := os.RemoveAll(filepath.Join(dir, e.Name())); err != nil {
			return err
		}
	}
	return nil
}

// insideRoot reports whether dir is rootfs itself or below it, after resolving
// every symlink on the way. A layer that ships "x -> /etc" and then writes
// "x/passwd" fails here.
func insideRoot(rootfs, dir string) bool {
	root, err := filepath.EvalSymlinks(rootfs)
	if err != nil {
		root = filepath.Clean(rootfs)
	}
	cur := filepath.Clean(dir)
	for {
		resolved, err := filepath.EvalSymlinks(cur)
		if err == nil {
			rel, err := filepath.Rel(root, resolved)
			return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return false
		}
		cur = parent
	}
}
