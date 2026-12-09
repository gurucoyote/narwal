//go:build linux

package narwal

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// Store layout. Everything lives under one directory so that removing it
// removes everything this tool ever wrote:
//
//	<root>/images/<key>/rootfs     the unpacked image layers
//	<root>/images/<key>/image.json the image config (env, cmd, workdir)
//	<root>/boxes/<name>/spec.json  what the box was started with
//	<root>/boxes/<name>/log        its output
//	<root>/boxes/<name>/status.json  exit code once it ended
func storeRoot() string {
	if v := os.Getenv("NARWAL_ROOT"); v != "" {
		return v
	}
	if dir := os.Getenv("XDG_CACHE_HOME"); dir != "" {
		return filepath.Join(dir, "narwal")
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return filepath.Join(os.TempDir(), "narwal")
	}
	return filepath.Join(home, ".cache", "narwal")
}

func imagesDir() string          { return filepath.Join(storeRoot(), "images") }
func boxesDir() string           { return filepath.Join(storeRoot(), "boxes") }
func imageDir(key string) string { return filepath.Join(imagesDir(), key) }

// ref is a parsed image reference.
type ref struct {
	Registry string // host to talk to
	Repo     string // path in the registry
	Tag      string // tag or digest
}

func (r ref) String() string {
	if r.Tag == "" {
		return r.Registry + "/" + r.Repo
	}
	return r.Registry + "/" + r.Repo + ":" + r.Tag
}

// key is the directory name for this reference: stable across pulls of the same
// tag, so that a second pull of an unchanged tag reuses the unpacked rootfs.
func (r ref) key() string {
	s := r.Registry + "/" + r.Repo + ":" + r.Tag
	s = strings.NewReplacer("/", "_", ":", "_", "@", "_", ".", "_").Replace(s)
	return s
}

// parseRef reads the forms an agent types: "alpine", "alpine:3.20",
// "library/alpine", "ghcr.io/owner/app:tag", "localhost:5000/app".
func parseRef(s string) (ref, error) {
	if s == "" {
		return ref{}, fmt.Errorf("empty image reference")
	}
	var r ref
	rest := s
	// A registry host is the first component when it looks like a host: it
	// contains a dot or a colon, or it is "localhost".
	if i := strings.IndexByte(rest, '/'); i > 0 {
		first := rest[:i]
		if strings.ContainsAny(first, ".:") || first == "localhost" {
			r.Registry = first
			rest = rest[i+1:]
		}
	}
	// Tag or digest.
	if i := strings.IndexByte(rest, '@'); i >= 0 {
		// A digest, not a tag: keep the form the registry expects after
		// /manifests/, without the separator.
		r.Repo, r.Tag = rest[:i], rest[i+1:]
	} else if i := strings.LastIndexByte(rest, ':'); i > 0 {
		r.Repo, r.Tag = rest[:i], rest[i+1:]
	} else {
		r.Repo, r.Tag = rest, "latest"
	}
	if r.Registry == "" {
		r.Registry = "docker.io"
	}
	if !strings.Contains(r.Repo, "/") && r.Registry == "docker.io" {
		r.Repo = "library/" + r.Repo
	}
	if r.Repo == "" {
		return ref{}, fmt.Errorf("image %q has no repository name", s)
	}
	return r, nil
}

// endpoint is the HTTP host for a registry name; Docker Hub keeps its own.
func (r ref) endpoint() string {
	if r.Registry == "docker.io" || r.Registry == "index.docker.io" {
		return "registry-1.docker.io"
	}
	return r.Registry
}

// imageConfig is the part of an image's config blob this tool uses.
type imageConfig struct {
	Architecture string `json:"architecture"`
	OS           string `json:"os"`
	Config       struct {
		Env        []string `json:"Env"`
		Entrypoint []string `json:"Entrypoint"`
		Cmd        []string `json:"Cmd"`
		WorkingDir string   `json:"WorkingDir"`
		User       string   `json:"User"`
		// EXPOSE and LABEL are not read by the runtime, but docker keeps them
		// in the image, and "inspect" is where an agent looks for them.
		ExposedPorts map[string]struct{} `json:"ExposedPorts,omitempty"`
		Labels       map[string]string   `json:"Labels,omitempty"`
		// Healthcheck is the image's own check; a box inherits it unless a
		// flag or a compose entry replaces it.
		Healthcheck *imageHealthcheck `json:"Healthcheck,omitempty"`
	} `json:"config"`
	Author string `json:"author,omitempty"`
	RootFS struct {
		DiffIDs []string `json:"diff_ids"`
	} `json:"rootfs"`
}

func readImageConfig(dir string) (imageConfig, error) {
	var c imageConfig
	b, err := os.ReadFile(filepath.Join(dir, "image.json"))
	if err != nil {
		return c, err
	}
	err = json.Unmarshal(b, &c)
	return c, err
}

// boxState is one line of "narwal ps", kept on disk so that ps works from a new
// process without a server.
type boxState struct {
	Name     string    `json:"name"`
	ID       string    `json:"id"`
	PID      int       `json:"pid"`
	Image    string    `json:"image"`
	ImageID  string    `json:"image_id"`
	Argv     []string  `json:"argv"`
	Created  time.Time `json:"created"`
	ExitCode int       `json:"exit_code"`
	Exited   bool      `json:"exited"`
}

// newID is the box identifier: 64 hex digits, the same length as Docker's.
func newID() string {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return shortID(time.Now().String())
	}
	return hex.EncodeToString(b[:])
}

// imageDirResolved follows a tag alias to the directory that holds the data.
// "narwal tag" writes only an alias file, so every reader has to come through
// here - a reader that opens imageDir(key) directly sees an empty image.
func imageDirResolved(key string) string {
	dir := imageDir(key)
	for i := 0; i < 8; i++ {
		b, err := os.ReadFile(filepath.Join(dir, "alias"))
		if err != nil {
			return dir
		}
		dir = imageDir(strings.TrimSpace(string(b)))
	}
	return dir
}

func writeBoxState(dir string, st boxState) error {
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "status.json"), b, 0o644)
}

func readBoxState(dir string) (boxState, error) {
	var st boxState
	b, err := os.ReadFile(filepath.Join(dir, "status.json"))
	if err != nil {
		return st, err
	}
	err = json.Unmarshal(b, &st)
	return st, err
}

// defaultPlatform is the image variant to pick from a multi-arch manifest.
func defaultPlatform() string {
	arch := runtime.GOARCH
	switch arch {
	case "arm64", "amd64", "arm", "386", "riscv64", "ppc64le", "s390x":
	default:
		arch = "amd64"
	}
	return "linux/" + arch
}

func boxDir(name string) string { return filepath.Join(boxesDir(), name) }

// validName guards every name that becomes a directory or a file under the
// store: a box, a compose project, a network. "/" and ".." would otherwise
// steer writes and reads out of the store; the rest is docker's own alphabet,
// so a name that works in docker works here.
func validName(kind, s string) error {
	if s == "" {
		return fmt.Errorf("the %s name is empty", kind)
	}
	for i, r := range s {
		ok := r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' ||
			r == '.' || r == '_' || r == '-'
		if !ok {
			return fmt.Errorf("%s name %q contains %q; use letters, digits, dot, underscore and dash", kind, s, string(r))
		}
		if i == 0 && (r == '.' || r == '-' || r == '_') {
			return fmt.Errorf("%s name %q starts with %q; start with a letter or a digit", kind, s, string(r))
		}
	}
	return nil
}
