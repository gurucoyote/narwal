//go:build linux

package narwal

import (
	"archive/tar"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// runSave is "narwal save": write a store image as an archive "docker load" can
// read, and "narwal load" can read again.
//
// The honest limitation, and why it is acceptable: the store keeps the unpacked
// tree, not the original layers. So this writes ONE layer holding the whole
// rootfs. The image that comes back is byte-for-byte the tree, but it is not
// bit-for-bit the original image - its layer digests differ. For "take my image
// to another machine" that is what matters; for "reproduce the exact digest"
// it is not, and the file says so in its own name (narwal-save).
func runSave(args []string, stdout, stderr *os.File) int {
	var image, out string
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "-o" || a == "--output":
			if i+1 >= len(args) {
				fmt.Fprintln(stderr, "narwal save: -o needs a file")
				return 2
			}
			i++
			out = args[i]
		case strings.HasPrefix(a, "-o="):
			out = strings.TrimPrefix(a, "-o=")
		case strings.HasPrefix(a, "-") && a != "-":
			fmt.Fprintf(stderr, "narwal save: unknown flag %q\n", a)
			return 2
		default:
			if image == "" {
				image = a
			}
		}
	}
	if image == "" {
		fmt.Fprintln(stderr, "narwal save: usage: narwal save IMAGE [-o DATEI]")
		return 2
	}
	r, err := parseRef(image)
	if err != nil {
		fmt.Fprintf(stderr, "narwal save: %v\n", err)
		return 1
	}
	dir := imageDirResolved(r.key())
	cfg, err := os.ReadFile(filepath.Join(dir, "image.json"))
	if err != nil {
		fmt.Fprintf(stderr, "narwal save: no image %q in the store\n", image)
		return 1
	}
	rootfs := filepath.Join(dir, "rootfs")
	if !dirExists(rootfs) {
		fmt.Fprintf(stderr, "narwal save: %s has no rootfs\n", image)
		return 1
	}
	ref := readRefLine(dir)
	if ref == "" {
		ref = image
	}

	// The layer is written first, to a temporary file: its digest has to go into
	// the config, because Docker rejects an archive whose rootfs.diff_ids do not
	// match the layers it carries (measured: "Some layer tarfiles are missing").
	lf, err := os.CreateTemp("", "narwal-save-layer-*.tar")
	if err != nil {
		fmt.Fprintf(stderr, "narwal save: %v\n", err)
		return 1
	}
	defer os.Remove(lf.Name())
	defer lf.Close()
	lw := tar.NewWriter(lf)
	if err := writeLayerTar(lw, rootfs); err != nil {
		fmt.Fprintf(stderr, "narwal save: %v\n", err)
		return 1
	}
	if err := lw.Close(); err != nil {
		fmt.Fprintf(stderr, "narwal save: %v\n", err)
		return 1
	}
	lf.Seek(0, 0)
	hasher := sha256.New()
	if _, err := io.Copy(hasher, lf); err != nil {
		fmt.Fprintf(stderr, "narwal save: %v\n", err)
		return 1
	}
	diffID := hex.EncodeToString(hasher.Sum(nil))
	lf.Seek(0, 0)
	layerSize, err := lf.Seek(0, io.SeekEnd)
	if err != nil {
		fmt.Fprintf(stderr, "narwal save: %v\n", err)
		return 1
	}
	lf.Seek(0, 0)

	cfg = withSingleDiffID(cfg, diffID)
	// The config we write is the config we hold, so the ID is its digest - the
	// same rule Docker uses for an image ID.
	sum := sha256.Sum256(cfg)
	id := hex.EncodeToString(sum[:])
	manifest := []dockerManifest{{
		Config:   id + ".json",
		RepoTags: []string{ref},
		Layers:   []string{"layer.tar"},
	}}
	manBytes, err := json.Marshal(manifest)
	if err != nil {
		fmt.Fprintf(stderr, "narwal save: %v\n", err)
		return 1
	}

	var w io.Writer = stdout
	if out != "" && out != "-" {
		f, err := os.Create(out)
		if err != nil {
			fmt.Fprintf(stderr, "narwal save: %v\n", err)
			return 1
		}
		defer f.Close()
		w = f
	}
	tw := tar.NewWriter(w)

	writeFile := func(name string, body []byte, mode int64) error {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: mode, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
			return err
		}
		_, err := tw.Write(body)
		return err
	}

	if err := writeFile(id+".json", cfg, 0o644); err != nil {
		fmt.Fprintf(stderr, "narwal save: %v\n", err)
		return 1
	}
	if err := writeFile("manifest.json", manBytes, 0o644); err != nil {
		fmt.Fprintf(stderr, "narwal save: %v\n", err)
		return 1
	}
	if err := tw.WriteHeader(&tar.Header{Name: "layer.tar", Mode: 0o644, Size: layerSize, Typeflag: tar.TypeReg}); err != nil {
		fmt.Fprintf(stderr, "narwal save: %v\n", err)
		return 1
	}
	if _, err := io.Copy(tw, lf); err != nil {
		fmt.Fprintf(stderr, "narwal save: %v\n", err)
		return 1
	}
	if err := tw.Close(); err != nil {
		fmt.Fprintf(stderr, "narwal save: %v\n", err)
		return 1
	}
	if out != "" && out != "-" {
		fmt.Fprintf(stdout, "Saved image: %s -> %s\n", ref, out)
	}
	return 0
}

// writeLayerTar appends the rootfs as layer.tar, without the leading slash and
// without crossing into the store's own bookkeeping files.
func writeLayerTar(tw *tar.Writer, rootfs string) error {
	entries := 0
	err := filepath.Walk(rootfs, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(rootfs, p)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		entries++
		link := ""
		if info.Mode()&os.ModeSymlink != 0 {
			// FileInfoHeader cannot know the target; without it the entry is a
			// symlink to nowhere and loading fails on the first such path.
			link, err = os.Readlink(p)
			if err != nil {
				return err
			}
		}
		h, err := tar.FileInfoHeader(info, link)
		if err != nil {
			return err
		}
		h.Name = filepath.ToSlash(rel)
		if info.IsDir() {
			h.Name += "/"
		}
		// Ownership in the store is meaningless for the receiver; root is what a
		// container image says.
		h.Uid, h.Gid = 0, 0
		if err := tw.WriteHeader(h); err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		f, err := os.Open(p)
		if err != nil {
			return err
		}
		defer f.Close()
		_, err = io.Copy(tw, f)
		return err
	})
	if err != nil {
		return err
	}
	if entries == 0 {
		return fmt.Errorf("the rootfs is empty")
	}
	return nil
}

// withSingleDiffID rewrites the config so it describes the one layer this
// archive carries: its rootfs.diff_ids and its history have to agree with
// reality, otherwise a Docker-style loader refuses the file.
func withSingleDiffID(cfg []byte, diffID string) []byte {
	var v map[string]any
	if err := json.Unmarshal(cfg, &v); err != nil {
		return cfg
	}
	v["rootfs"] = map[string]any{
		"type":     "layers",
		"diff_ids": []string{"sha256:" + diffID},
	}
	v["history"] = []map[string]any{{
		"created":    time.Now().UTC().Format(time.RFC3339),
		"created_by": "narwal save (one layer holding the whole tree)",
	}}
	out, err := json.Marshal(v)
	if err != nil {
		return cfg
	}
	return out
}
