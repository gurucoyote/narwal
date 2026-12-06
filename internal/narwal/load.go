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
)

// dockerManifest is one entry of manifest.json in a "docker save" archive.
type dockerManifest struct {
	Config   string   `json:"Config"`
	RepoTags []string `json:"RepoTags"`
	Layers   []string `json:"Layers"`
}

// ociIndex is index.json in an OCI image archive.
type ociIndex struct {
	Manifests []struct {
		Digest      string            `json:"digest"`
		MediaType   string            `json:"mediaType"`
		Annotations map[string]string `json:"annotations"`
	} `json:"manifests"`
}

// ociManifest is blobs/sha256/<digest> for an image manifest.
type ociManifest struct {
	Config struct {
		Digest string `json:"digest"`
	} `json:"config"`
	Layers []struct {
		Digest string `json:"digest"`
	} `json:"layers"`
}

// runLoad is "narwal load", the equivalent of docker load: an image archive on
// disk or on stdin becomes an entry in the store.
//
// Two formats are read: the one "docker save" writes (manifest.json, layer
// directories, config file) and the OCI archive (index.json, blobs/sha256/...).
// The layers go through the same extractLayer as a pull, so whiteouts and the
// path check apply unchanged.
func runLoad(args []string, stdin, stdout, stderr *os.File) int {
	var file string
	quiet := false
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "-i" || a == "--input":
			if i+1 >= len(args) {
				fmt.Fprintln(stderr, "narwal load: -i needs a file")
				return 2
			}
			i++
			file = args[i]
		case strings.HasPrefix(a, "-i="):
			file = strings.TrimPrefix(a, "-i=")
		case a == "-q" || a == "--quiet":
			quiet = true
		case strings.HasPrefix(a, "-") && a != "-":
			fmt.Fprintf(stderr, "narwal load: unknown flag %q\n", a)
			return 2
		default:
			file = a
		}
	}

	var src io.Reader = stdin
	if file != "" && file != "-" {
		f, err := os.Open(file)
		if err != nil {
			fmt.Fprintf(stderr, "narwal load: %v\n", err)
			return 1
		}
		defer f.Close()
		src = f
	}

	tmp, err := os.MkdirTemp("", "narwal-load-*")
	if err != nil {
		fmt.Fprintf(stderr, "narwal load: %v\n", err)
		return 1
	}
	defer os.RemoveAll(tmp)

	if err := untarAll(src, tmp); err != nil {
		fmt.Fprintf(stderr, "narwal load: %v\n", err)
		return 1
	}

	img, err := readArchive(tmp)
	if err != nil {
		fmt.Fprintf(stderr, "narwal load: %v\n", err)
		return 1
	}

	// The store entry is built next to the final place and moved in at the end,
	// so a failed unpack never leaves a half-image behind.
	if img.ref == "" {
		img.ref = "loaded/" + img.id[:12] + ":latest"
	}
	r, err := parseRef(img.ref)
	if err != nil {
		fmt.Fprintf(stderr, "narwal load: %v\n", err)
		return 1
	}
	dest := imageDir(r.key())
	if fileExists(filepath.Join(dest, "image.json")) {
		if !quiet {
			fmt.Fprintf(stdout, "Loaded image: %s\n", img.ref)
		}
		return 0
	}
	staging := dest + ".loading"
	os.RemoveAll(staging)
	rootfs := filepath.Join(staging, "rootfs")
	if err := os.MkdirAll(rootfs, 0o755); err != nil {
		fmt.Fprintf(stderr, "narwal load: %v\n", err)
		return 1
	}
	for _, layer := range img.layers {
		if err := extractLayer(layer, rootfs); err != nil {
			os.RemoveAll(staging)
			fmt.Fprintf(stderr, "narwal load: layer %s: %v\n", filepath.Base(layer), err)
			return 1
		}
	}
	if err := os.WriteFile(filepath.Join(staging, "image.json"), img.config, 0o644); err != nil {
		os.RemoveAll(staging)
		fmt.Fprintf(stderr, "narwal load: %v\n", err)
		return 1
	}
	os.WriteFile(filepath.Join(staging, "manifest-digest"), []byte(img.digest+"\n"), 0o644)
	os.WriteFile(filepath.Join(staging, "ref"), []byte(img.ref+"\n"), 0o644)
	os.MkdirAll(imagesDir(), 0o755)
	if err := os.Rename(staging, dest); err != nil {
		os.RemoveAll(staging)
		fmt.Fprintf(stderr, "narwal load: %v\n", err)
		return 1
	}
	if !quiet {
		fmt.Fprintf(stdout, "Loaded image: %s\n", img.ref)
	}
	return 0
}

// loadedImage is what an archive yields once it has been unpacked to a temp dir.
type loadedImage struct {
	ref    string
	digest string
	id     string
	config []byte
	layers []string
}

// untarAll unpacks an archive into dir, refusing entries that leave it.
func untarAll(r io.Reader, dir string) error {
	tr := tar.NewReader(r)
	n := 0
	for {
		h, err := tr.Next()
		if err == io.EOF {
			if n == 0 {
				return fmt.Errorf("the file is empty or not a tar archive")
			}
			return nil
		}
		if err != nil {
			return fmt.Errorf("not a tar archive: %w", err)
		}
		target, err := pathInTree(dir, h.Name)
		if err != nil {
			return err
		}
		switch h.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o755); err != nil {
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
			n++
		case tar.TypeSymlink:
			os.MkdirAll(filepath.Dir(target), 0o755)
			os.Remove(target)
			if err := os.Symlink(h.Linkname, target); err != nil {
				return err
			}
		case tar.TypeLink:
			src, err := pathIn(dir, h.Linkname)
			if err != nil {
				return err
			}
			os.MkdirAll(filepath.Dir(target), 0o755)
			os.Remove(target)
			if err := os.Link(src, target); err != nil {
				return err
			}
		}
	}
}

// readArchive decides which of the two layouts the unpacked archive has.
func readArchive(dir string) (loadedImage, error) {
	if fileExists(filepath.Join(dir, "manifest.json")) {
		return readDockerSave(dir)
	}
	if fileExists(filepath.Join(dir, "index.json")) {
		return readOCIArchive(dir)
	}
	return loadedImage{}, fmt.Errorf("neither manifest.json (docker save) nor index.json (OCI archive) found")
}

func readDockerSave(dir string) (loadedImage, error) {
	b, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil {
		return loadedImage{}, err
	}
	var mans []dockerManifest
	if err := json.Unmarshal(b, &mans); err != nil {
		return loadedImage{}, fmt.Errorf("manifest.json: %w", err)
	}
	if len(mans) == 0 {
		return loadedImage{}, fmt.Errorf("manifest.json lists no image")
	}
	m := mans[0]
	// Config and layer names come from the archive, so they get the same
	// treatment as any other name from outside: inside the unpacked tree.
	cfgPath, err := pathInTree(dir, m.Config)
	if err != nil {
		return loadedImage{}, fmt.Errorf("config %s: %w", m.Config, err)
	}
	cfg, err := os.ReadFile(cfgPath)
	if err != nil {
		return loadedImage{}, fmt.Errorf("config %s: %w", m.Config, err)
	}
	// Docker's image ID is the digest of the config file; keep that identity.
	sum := sha256.Sum256(cfg)
	id := hex.EncodeToString(sum[:])
	layers := make([]string, 0, len(m.Layers))
	for _, l := range m.Layers {
		p, err := pathInTree(dir, l)
		if err != nil {
			return loadedImage{}, fmt.Errorf("layer %s: %w", l, err)
		}
		if !fileExists(p) {
			return loadedImage{}, fmt.Errorf("layer %s missing from the archive", l)
		}
		layers = append(layers, p)
	}
	ref := ""
	if len(m.RepoTags) > 0 {
		ref = m.RepoTags[0]
	}
	return loadedImage{ref: ref, digest: "sha256:" + id, id: id, config: cfg, layers: layers}, nil
}

func readOCIArchive(dir string) (loadedImage, error) {
	b, err := os.ReadFile(filepath.Join(dir, "index.json"))
	if err != nil {
		return loadedImage{}, err
	}
	var idx ociIndex
	if err := json.Unmarshal(b, &idx); err != nil {
		return loadedImage{}, fmt.Errorf("index.json: %w", err)
	}
	if len(idx.Manifests) == 0 {
		return loadedImage{}, fmt.Errorf("index.json lists no image")
	}
	md := idx.Manifests[0].Digest
	mp, err := blobPath(dir, md)
	if err != nil {
		return loadedImage{}, fmt.Errorf("manifest %s: %w", md, err)
	}
	mb, err := os.ReadFile(mp)
	if err != nil {
		return loadedImage{}, fmt.Errorf("manifest %s: %w", md, err)
	}
	var man ociManifest
	if err := json.Unmarshal(mb, &man); err != nil {
		return loadedImage{}, fmt.Errorf("manifest %s: %w", md, err)
	}
	cfgPath, err := blobPath(dir, man.Config.Digest)
	if err != nil {
		return loadedImage{}, fmt.Errorf("config %s: %w", man.Config.Digest, err)
	}
	cfg, err := os.ReadFile(cfgPath)
	if err != nil {
		return loadedImage{}, fmt.Errorf("config %s: %w", man.Config.Digest, err)
	}
	layers := make([]string, 0, len(man.Layers))
	for _, l := range man.Layers {
		p, err := blobPath(dir, l.Digest)
		if err != nil {
			return loadedImage{}, fmt.Errorf("layer %s: %w", l.Digest, err)
		}
		if !fileExists(p) {
			return loadedImage{}, fmt.Errorf("layer %s missing from the archive", l.Digest)
		}
		layers = append(layers, p)
	}
	ref := ""
	if a := idx.Manifests[0].Annotations; a != nil {
		ref = a["org.opencontainers.image.ref.name"]
	}
	id := strings.TrimPrefix(man.Config.Digest, "sha256:")
	if len(id) > 64 {
		id = id[:64]
	}
	return loadedImage{ref: ref, digest: md, id: id, config: cfg, layers: layers}, nil
}

func blobPath(dir, digest string) (string, error) {
	rest, ok := strings.CutPrefix(digest, "sha256:")
	if !ok || len(rest) != 64 {
		return "", fmt.Errorf("digest %q is not a sha256 digest", digest)
	}
	if _, err := hex.DecodeString(rest); err != nil {
		return "", fmt.Errorf("digest %q is not a sha256 digest", digest)
	}
	return filepath.Join(dir, "blobs", "sha256", rest), nil
}
