//go:build linux

package narwal

import (
	"archive/tar"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// runCP is "narwal cp", the equivalent of docker cp.
//
//	A box:path   a path inside a box or an image
//	hostpath     a path on the host
//	-            a tar stream on stdout (source) or stdin (destination)
//
// One difference has to be honest, because it comes from the design and not
// from laziness: a running box is read through /proc/<pid>/root, so a copy
// works while the box lives. A box that has exited has no merged view any
// more - it is unmounted with the box - so its writes live in upper/, and a
// read looks in upper/ first and in the image's rootfs second. Writing into an
// exited box or into an image is refused instead of silently landing somewhere
// the next run will not see.
func runCP(args []string, stdin, stdout, stderr *os.File) int {
	if len(args) != 2 {
		fmt.Fprintln(stderr, "narwal cp: usage: narwal cp SRC DST  (BOX:/path, host path, or - for a tar stream)")
		return 2
	}
	src, srcBox, srcRemote := splitCP(args[0])
	dst, dstBox, dstRemote := splitCP(args[1])
	if srcRemote == dstRemote {
		fmt.Fprintln(stderr, "narwal cp: one side has to be a box path")
		return 2
	}

	// Source side.
	if srcBox != "" {
		base, writable, err := resolveSide(srcBox, srcRemote, false)
		if err != nil {
			fmt.Fprintf(stderr, "narwal cp: %v\n", err)
			return 1
		}
		_ = writable
		src, err = pathIn(base, srcRemote)
		if err != nil {
			fmt.Fprintf(stderr, "narwal cp: %v\n", err)
			return 1
		}
	}
	// Destination side.
	if dstBox != "" {
		base, writable, err := resolveSide(dstBox, dstRemote, true)
		if err != nil {
			fmt.Fprintf(stderr, "narwal cp: %v\n", err)
			return 1
		}
		if !writable {
			fmt.Fprintf(stderr, "narwal cp: %s is not running; its root is read-only (see docs/design/narwal-docker-compat.md)\n", dstBox)
			return 1
		}
		dst, err = pathIn(base, dstRemote)
		if err != nil {
			fmt.Fprintf(stderr, "narwal cp: %v\n", err)
			return 1
		}
	}

	switch {
	case dst == "-":
		if err := tarOut(src, stdout); err != nil {
			fmt.Fprintf(stderr, "narwal cp: %v\n", err)
			return 1
		}
		return 0
	case src == "-":
		if err := tarIn(stdin, dst); err != nil {
			fmt.Fprintf(stderr, "narwal cp: %v\n", err)
			return 1
		}
		return 0
	default:
		if err := copyTree(src, dst); err != nil {
			fmt.Fprintf(stderr, "narwal cp: %v\n", err)
			return 1
		}
		return 0
	}
}

// splitCP separates "name:/path" into its parts. A Windows drive letter would
// look like a box name, which is why this only runs on Linux builds.
func splitCP(s string) (local, box, remote string) {
	if s == "-" {
		return "-", "", ""
	}
	i := strings.IndexByte(s, ':')
	if i <= 0 {
		return s, "", ""
	}
	return "", s[:i], s[i+1:]
}

// resolveSide gives the host directory that stands for a box's or an image's
// root. writable says whether a write through it will be seen by the next run.
func resolveSide(name, inside string, forWrite bool) (string, bool, error) {
	if dir := boxDir(name); dirExists(dir) {
		st, err := readBoxState(dir)
		if err != nil {
			return "", false, fmt.Errorf("%s: %v", name, err)
		}
		code, done := readExitCode(dir)
		_ = code
		if !done && boxAlive(st.PID) {
			root := fmt.Sprintf("/proc/%d/root", st.PID)
			if dirExists(root) {
				return root, true, nil
			}
		}
		upper := filepath.Join(dir, "upper")
		if forWrite {
			return upper, false, nil
		}
		// A read looks in the layer first and only then in the image: upper
		// exists for every box, so returning it unconditionally meant a read of
		// a stopped box never found a file it had not written itself.
		if dirExists(upper) {
			if p, err := pathIn(upper, inside); err == nil {
				if _, err := os.Lstat(p); err == nil {
					return upper, false, nil
				}
			}
		}
		// A read of a stopped box falls back to the image it ran on.
		if st.Image != "" {
			r, err := parseRef(st.Image)
			if err == nil {
				if rd := filepath.Join(imageDirResolved(r.key()), "rootfs"); dirExists(rd) {
					return rd, false, nil
				}
			}
		}
		return upper, false, nil
	}
	r, err := parseRef(name)
	if err != nil {
		return "", false, fmt.Errorf("%s: no such box or image", name)
	}
	rd := filepath.Join(imageDirResolved(r.key()), "rootfs")
	if !dirExists(rd) {
		return "", false, fmt.Errorf("%s: no such box or image", name)
	}
	if forWrite {
		return rd, false, nil
	}
	return rd, false, nil
}

// pathIn maps a box path onto a host path, never leaving the root.
func pathIn(root, p string) (string, error) {
	p = path.Clean("/" + p)
	full := filepath.Join(root, filepath.FromSlash(p))
	rel, err := filepath.Rel(root, full)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("%q leaves the box", p)
	}
	return full, nil
}

func dirExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.IsDir()
}

// copyTree copies a file or a directory tree, creating parents as needed.
func copyTree(src, dst string) error {
	st, err := os.Stat(src)
	if err != nil {
		return err
	}
	if !st.IsDir() {
		return copyOne(src, dst, st)
	}
	if st, err := os.Stat(dst); err == nil && !st.IsDir() {
		return fmt.Errorf("%s is a file, not a directory", dst)
	}
	return filepath.Walk(src, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if info.IsDir() {
			return os.MkdirAll(target, info.Mode().Perm())
		}
		return copyOne(p, target, info)
	})
}

func copyOne(src, dst string, info os.FileInfo) error {
	// "cat dir dst" is a mistake docker cp also refuses.
	if st, err := os.Stat(dst); err == nil && st.IsDir() {
		dst = filepath.Join(dst, filepath.Base(src))
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, info.Mode().Perm())
	if err != nil {
		return err
	}
	defer out.Close()
	if _, err := io.Copy(out, in); err != nil {
		return err
	}
	return out.Close()
}

// tarOut writes a file or tree as a tar stream, the way "docker cp c:/p -" does.
func tarOut(src string, w io.Writer) error {
	tw := tar.NewWriter(w)
	defer tw.Close()
	base := filepath.Dir(src)
	return filepath.Walk(src, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(base, p)
		if err != nil {
			return err
		}
		h, err := tar.FileInfoHeader(info, "")
		if err != nil {
			return err
		}
		h.Name = filepath.ToSlash(rel)
		if err := tw.WriteHeader(h); err != nil {
			return err
		}
		if info.Mode().IsRegular() {
			f, err := os.Open(p)
			if err != nil {
				return err
			}
			defer f.Close()
			if _, err := io.Copy(tw, f); err != nil {
				return err
			}
		}
		return nil
	})
}

// pathInTree is pathIn plus the symlink check: the entry may not land in a
// directory that resolves outside root, however the name was spelled.
func pathInTree(root, p string) (string, error) {
	full, err := pathIn(root, p)
	if err != nil {
		return "", err
	}
	if !insideRoot(root, filepath.Dir(full)) {
		return "", fmt.Errorf("%q leaves the box through a symlink", p)
	}
	return full, nil
}

// tarIn unpacks a tar stream into a directory, refusing entries that escape it.
func tarIn(r io.Reader, dst string) error {
	tr := tar.NewReader(r)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		target, err := pathInTree(dst, h.Name)
		if err != nil {
			return err
		}
		switch h.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, os.FileMode(h.Mode).Perm()); err != nil {
				return err
			}
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			f, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, os.FileMode(h.Mode).Perm())
			if err != nil {
				return err
			}
			if _, err := io.Copy(f, tr); err != nil {
				f.Close()
				return err
			}
			f.Close()
		case tar.TypeSymlink:
			os.Remove(target)
			if err := os.Symlink(h.Linkname, target); err != nil {
				return err
			}
		}
	}
}
