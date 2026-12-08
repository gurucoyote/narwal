//go:build linux

package narwal

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// registry talks to one repository with the token the registry asks for.
//
// It is here instead of a library because akmesh has a size budget and because
// the pull path is what decides whether a foreign image can be trusted at all:
// each blob is checked against its digest before a single byte is unpacked.
type registry struct {
	ref    ref
	token  string
	client *http.Client
}

func newRegistry(r ref) *registry {
	return &registry{ref: r, client: &http.Client{Timeout: 10 * time.Minute}}
}

func (g *registry) url(path string) string {
	scheme := "https"
	if isLoopbackEndpoint(g.ref.endpoint()) {
		scheme = "http"
	}
	return scheme + "://" + g.ref.endpoint() + path
}

// isLoopbackEndpoint answers for the host itself, not for anything that merely
// starts with it: "localhost.evil.com" is a name on the internet, and pulling
// it over http because of the prefix is a downgrade nobody asked for.
func isLoopbackEndpoint(endpoint string) bool {
	host := endpoint
	if h, _, err := net.SplitHostPort(endpoint); err == nil {
		host = h
	}
	host = strings.Trim(host, "[]")
	if host == "localhost" {
		return true
	}
	if ip := net.ParseIP(host); ip != nil {
		return ip.IsLoopback()
	}
	return false
}

// do sends a request, asks for a token on the first 401 and retries once.
func (g *registry) do(method, path string, accept string) (*http.Response, error) {
	attempt := func() (*http.Response, error) {
		req, err := http.NewRequest(method, g.url(path), nil)
		if err != nil {
			return nil, err
		}
		if accept != "" {
			req.Header.Set("Accept", accept)
		}
		if g.token != "" {
			req.Header.Set("Authorization", "Bearer "+g.token)
		}
		return g.client.Do(req)
	}
	resp, err := attempt()
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusUnauthorized {
		return resp, nil
	}
	hdr := resp.Header.Get("Www-Authenticate")
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if err := g.authorize(hdr); err != nil {
		return nil, err
	}
	return attempt()
}

// authorize turns a "Bearer realm=...,service=...,scope=..." challenge into a
// token. Anonymous tokens are enough for public images, which is the case this
// stage covers.
func (g *registry) authorize(challenge string) error {
	if !strings.HasPrefix(strings.ToLower(challenge), "bearer ") {
		return fmt.Errorf("registry asked for %q, which this tool does not do", challenge)
	}
	params := map[string]string{}
	for _, part := range strings.Split(challenge[len("Bearer "):], ",") {
		k, v, ok := strings.Cut(strings.TrimSpace(part), "=")
		if !ok {
			continue
		}
		params[strings.ToLower(k)] = strings.Trim(v, `"`)
	}
	realm := params["realm"]
	if realm == "" {
		return fmt.Errorf("registry sent no realm in its challenge")
	}
	q := url.Values{}
	if s := params["service"]; s != "" {
		q.Set("service", s)
	}
	scope := params["scope"]
	if scope == "" {
		scope = "repository:" + g.ref.Repo + ":pull"
	}
	q.Set("scope", scope)
	resp, err := g.client.Get(realm + "?" + q.Encode())
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("token request answered %s", resp.Status)
	}
	var out struct {
		Token       string `json:"token"`
		AccessToken string `json:"access_token"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return err
	}
	g.token = out.Token
	if g.token == "" {
		g.token = out.AccessToken
	}
	if g.token == "" {
		return fmt.Errorf("registry returned an empty token")
	}
	return nil
}

// manifestTypes are the media types a registry may answer with.
const manifestTypes = "application/vnd.oci.image.index.v1+json," +
	"application/vnd.docker.distribution.manifest.list.v2+json," +
	"application/vnd.oci.image.manifest.v1+json," +
	"application/vnd.docker.distribution.manifest.v2+json"

// indexManifest is the multi-arch list.
type indexManifest struct {
	MediaType string `json:"mediaType"`
	Manifests []struct {
		MediaType string `json:"mediaType"`
		Digest    string `json:"digest"`
		Platform  struct {
			Architecture string `json:"architecture"`
			OS           string `json:"os"`
		} `json:"platform"`
	} `json:"manifests"`
}

// imageManifest is the per-arch manifest with the layer list.
type imageManifest struct {
	MediaType string `json:"mediaType"`
	Config    struct {
		Digest string `json:"digest"`
	} `json:"config"`
	Layers []struct {
		Digest string `json:"digest"`
	} `json:"layers"`
}

// fetchManifest resolves a tag or digest to the per-arch manifest and returns it
// with the digest that identifies it.
func (g *registry) fetchManifest(refPart string) (imageManifest, string, error) {
	var m imageManifest
	body, digest, err := g.getManifest(refPart)
	if err != nil {
		return m, "", err
	}
	var idx indexManifest
	if json.Unmarshal(body, &idx) == nil && len(idx.Manifests) > 0 {
		want := defaultPlatform()
		chosen := ""
		for _, e := range idx.Manifests {
			p := e.Platform.OS + "/" + e.Platform.Architecture
			if p == want {
				chosen = e.Digest
				break
			}
		}
		if chosen == "" {
			return m, "", fmt.Errorf("image has no variant for %s", want)
		}
		body, digest, err = g.getManifest(chosen)
		if err != nil {
			return m, "", err
		}
	}
	if err := json.Unmarshal(body, &m); err != nil {
		return m, "", fmt.Errorf("manifest is not readable: %w", err)
	}
	if len(m.Layers) == 0 {
		return m, "", fmt.Errorf("manifest lists no layers")
	}
	return m, digest, nil
}

func (g *registry) getManifest(refPart string) ([]byte, string, error) {
	resp, err := g.do("GET", "/v2/"+g.ref.Repo+"/manifests/"+refPart, manifestTypes)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 200))
		return nil, "", fmt.Errorf("manifest %s: %s: %s", refPart, resp.Status, strings.TrimSpace(string(snippet)))
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, "", err
	}
	digest := resp.Header.Get("Docker-Content-Digest")
	if digest == "" {
		sum := sha256.Sum256(body)
		digest = "sha256:" + hex.EncodeToString(sum[:])
	}
	return body, digest, nil
}

// fetchBlob downloads a blob into path, checking its digest on the way. A blob
// that does not match its digest is deleted, never unpacked.
func (g *registry) fetchBlob(digest, path string) error {
	resp, err := g.do("GET", "/v2/"+g.ref.Repo+"/blobs/"+digest, "")
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("blob %s: %s", digest, resp.Status)
	}
	tmp := path + ".part"
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	h := sha256.New()
	if _, err := io.Copy(io.MultiWriter(f, h), resp.Body); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	got := "sha256:" + hex.EncodeToString(h.Sum(nil))
	if !strings.HasPrefix(digest, "sha256:") || got != digest {
		os.Remove(tmp)
		return fmt.Errorf("blob %s arrived as %s, refusing it", digest, got)
	}
	return os.Rename(tmp, path)
}

// pull fetches and unpacks an image. It returns the store directory that holds
// the rootfs.
func pull(imageRef string, progress io.Writer) (string, error) {
	r, err := parseRef(imageRef)
	if err != nil {
		return "", err
	}
	g := newRegistry(r)
	fmt.Fprintf(progress, "narwal: pulling %s\n", r.String())

	m, digest, err := g.fetchManifest(r.Tag)
	if err != nil {
		return "", err
	}
	dir := imageDir(r.key())
	marker := filepath.Join(dir, "manifest-digest")
	if b, err := os.ReadFile(marker); err == nil && strings.TrimSpace(string(b)) == digest {
		if _, err := os.Stat(filepath.Join(dir, "image.json")); err == nil {
			fmt.Fprintf(progress, "narwal: %s is already unpacked\n", r.key())
			return dir, nil
		}
	}
	// Unpack into a staging directory and swap it in at the end: a refresh that
	// breaks halfway used to delete the image it was replacing, and the box
	// that ran from it was gone with it.
	stage := dir + ".incoming"
	if err := os.RemoveAll(stage); err != nil {
		return "", err
	}
	if err := os.MkdirAll(stage, 0o755); err != nil {
		return "", err
	}
	rootfs := filepath.Join(stage, "rootfs")
	if err := os.MkdirAll(rootfs, 0o755); err != nil {
		return "", err
	}

	// The config blob carries the defaults the box runs with.
	cfgTmp := filepath.Join(stage, "config.json")
	if err := g.fetchBlob(m.Config.Digest, cfgTmp); err != nil {
		return "", err
	}
	var cfg imageConfig
	if err := json.Unmarshal(mustRead(cfgTmp), &cfg); err != nil {
		return "", fmt.Errorf("image config is not readable: %w", err)
	}
	// The reference as typed, so "images" can name Repository and Tag again
	// instead of tearing the store key apart.
	if err := os.WriteFile(filepath.Join(stage, "ref"), []byte(imageRef+"\n"), 0o644); err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(stage, "image.json"), mustRead(cfgTmp), 0o644); err != nil {
		return "", err
	}
	os.Remove(cfgTmp)

	for i, layer := range m.Layers {
		fmt.Fprintf(progress, "narwal: layer %d/%d %s\n", i+1, len(m.Layers), shortDigest(layer.Digest))
		tmp := filepath.Join(stage, fmt.Sprintf("layer-%d.tar", i))
		if err := g.fetchBlob(layer.Digest, tmp); err != nil {
			return "", err
		}
		if err := extractLayer(tmp, rootfs); err != nil {
			os.Remove(tmp)
			return "", fmt.Errorf("layer %d: %w", i+1, err)
		}
		os.Remove(tmp)
	}
	if err := os.WriteFile(filepath.Join(stage, "manifest-digest"), []byte(digest+"\n"), 0o644); err != nil {
		return "", err
	}
	if err := swapIn(stage, dir); err != nil {
		os.RemoveAll(stage)
		return "", err
	}
	fmt.Fprintf(progress, "narwal: %s unpacked\n", r.key())
	return dir, nil
}

// swapIn puts the finished staging directory in place of the old image. The old
// one is moved aside first, so a failure between the two renames still leaves a
// complete image behind: at worst the old one, never half of the new.
func swapIn(stage, dir string) error {
	if _, err := os.Stat(dir); err != nil {
		return os.Rename(stage, dir)
	}
	old := dir + ".old"
	if err := os.RemoveAll(old); err != nil {
		return err
	}
	if err := os.Rename(dir, old); err != nil {
		return err
	}
	if err := os.Rename(stage, dir); err != nil {
		// Put the old image back; the caller cleans up the staging directory.
		os.Rename(old, dir)
		return err
	}
	return os.RemoveAll(old)
}

func mustRead(path string) []byte {
	b, _ := os.ReadFile(path)
	return b
}

func shortDigest(d string) string {
	if len(d) > 19 {
		return d[:19]
	}
	return d
}

// imageFor returns the store directory for an image, pulling it only when it is
// not there yet.
//
// The first version called pull() on every run, and pull() asks the registry for
// the manifest to compare digests - a network round trip in front of every box
// start. Measured: 0.94 s per run against podman's 0.72 s, all of it waiting.
// Using a local image without asking is also what docker run does; "narwal pull"
// is the command that refreshes.
func imageFor(image string, stderr *os.File) (string, error) {
	r, err := parseRef(image)
	if err != nil {
		return "", err
	}
	dir := imageDirResolved(r.key())
	if fileExists(filepath.Join(dir, "manifest-digest")) && fileExists(filepath.Join(dir, "image.json")) {
		return dir, nil
	}
	return pull(image, stderr)
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// runPull is the "narwal pull" command body.
func runPull(args []string, stdout, stderr *os.File) int {
	if !onlyWords("pull", args, stderr) {
		return 2
	}
	if len(args) == 0 {
		fmt.Fprintln(stderr, "narwal pull: name an image")
		return 2
	}
	dir, err := pull(args[0], stderr)
	if err != nil {
		fmt.Fprintf(stderr, "narwal pull: %v\n", err)
		return 1
	}
	fmt.Fprintln(stdout, dir)
	return 0
}
