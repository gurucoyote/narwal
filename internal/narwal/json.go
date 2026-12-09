//go:build linux

package narwal

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/gurucoyote/narwal/internal/version"
)

// The JSON shapes here follow Docker's documented --format json: one JSON
// object per line. That is a decision with a measurement attached.
//
// The reference reachable on this host is podman's docker compatibility shim
// (`docker version` and `podman --version` both report 5.8.0), and podman
// prints a JSON array with its own key set (Id, RepoTags, Namespaces, Pod).
// Real Docker uses ID, Repository/Tag for images and one object per line. So
// this file targets Docker's names and layout, and scripts/test-narwal-compat.sh
// compares only the fields both sides mean the same way, after normalisation.
// Byte equality with the local shim is neither achieved nor aimed at.
//
// Empty values are "" or 0 rather than absent, because a missing key is what
// breaks a parser.

type psEntry struct {
	ID         string `json:"ID"`
	Names      string `json:"Names"`
	Image      string `json:"Image"`
	ImageID    string `json:"ImageID"`
	Command    string `json:"Command"`
	CreatedAt  string `json:"CreatedAt"`
	RunningFor string `json:"RunningFor"`
	State      string `json:"State"`
	Status     string `json:"Status"`
	Ports      string `json:"Ports"`
	Mounts     string `json:"Mounts"`
	Networks   string `json:"Networks"`
	Labels     string `json:"Labels"`
	Size       string `json:"Size"`
	LocalVols  string `json:"LocalVolumes"`
	// Health is narwal's addition to docker's ps json; the same verdict is in
	// Status as "(healthy)" the way docker prints it.
	Health *psHealth `json:"Health,omitempty"`
}

type psHealth struct {
	Status        string `json:"Status"`
	FailingStreak int    `json:"FailingStreak"`
}

type imageEntry struct {
	ID         string   `json:"ID"`
	Repository string   `json:"Repository"`
	Tag        string   `json:"Tag"`
	RepoTags   []string `json:"RepoTags"`
	Digest     string   `json:"Digest"`
	CreatedAt  string   `json:"CreatedAt"`
	Created    string   `json:"CreatedSince"`
	Size       string   `json:"Size"`
	Virtual    string   `json:"VirtualSize"`
}

type versionEntry struct {
	Client versionHalf `json:"Client"`
	Server versionHalf `json:"Server"`
}

type versionHalf struct {
	Version string `json:"Version"`
	// Host is only set when narwal is embedded, e.g. "akmesh v0.3.0"; docker's
	// own version output has no such field and does not miss it.
	Host       string `json:"Host,omitempty"`
	APIVersion string `json:"ApiVersion"`
	GoVersion  string `json:"GoVersion"`
	Os         string `json:"Os"`
	Arch       string `json:"Arch"`
}

func printJSONLine(w io.Writer, v any) int {
	b, err := json.Marshal(v)
	if err != nil {
		return 1
	}
	fmt.Fprintln(w, string(b))
	return 0
}

// shortID is the 12-hex-digit form Docker prints for images and boxes.
func shortID(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])[:12]
}

func boxID(st boxState) string {
	if st.ID != "" {
		return st.ID
	}
	return shortID(st.Name + st.Created.Format(time.RFC3339Nano))
}

// statusParts renders Docker's "Up 3 seconds" and "Exited (0) 2 seconds ago".
// now is passed in so the text is reproducible in a test; the running path
// uses it, never time.Now.
func statusParts(st boxState, running bool, code int, done bool, now time.Time) (state, status, runningFor string) {
	age := now.Sub(st.Created).Truncate(time.Second)
	if age < time.Second {
		age = 0
	}
	if running {
		return "running", "Up " + ageText(age), ageText(age)
	}
	if done {
		s := fmt.Sprintf("Exited (%d)", code)
		if age > 0 {
			s += " " + ageText(age) + " ago"
		}
		return "exited", s, "Exited"
	}
	return "exited", "Exited", ageText(age)
}

// ageText says "0s" instead of "0s" padded oddly and never prints "-".
func ageText(d time.Duration) string {
	if d <= 0 {
		return "0s"
	}
	return d.String()
}

// labelsText renders the box's labels the way docker prints them in a table:
// sorted, key=value, comma separated.
func labelsText(labels map[string]string) string {
	if len(labels) == 0 {
		return ""
	}
	keys := make([]string, 0, len(labels))
	for k := range labels {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, k+"="+labels[k])
	}
	return strings.Join(parts, ",")
}

func mountsText(ms []mountSpec) string {
	parts := make([]string, 0, len(ms))
	for _, m := range ms {
		parts = append(parts, m.Src+"->"+m.Dst)
	}
	return strings.Join(parts, ",")
}

// portsText prints published ports the way docker ps does: "0.0.0.0:8080->80/tcp".
// A port this tool cannot parse is left out rather than printed half-formed.
func portsText(ports []string) string {
	parts := make([]string, 0, len(ports))
	for _, p := range ports {
		ip, hostPort, boxPort, proto, err := splitPort(p)
		if err != nil {
			continue
		}
		if ip == "" {
			ip = "0.0.0.0"
		}
		parts = append(parts, ip+":"+hostPort+"->"+boxPort+"/"+proto)
	}
	return strings.Join(parts, ",")
}

func readSpecOf(dir string) (runSpec, bool) {
	b, err := os.ReadFile(filepath.Join(dir, "spec.json"))
	if err != nil {
		return runSpec{}, false
	}
	var s runSpec
	if err := json.Unmarshal(b, &s); err != nil {
		return runSpec{}, false
	}
	return s, true
}

// psEntries builds the JSON view of the boxes. all=true shows stopped boxes
// too, the way docker ps -a does; docker ps alone shows the running ones.
func psEntries(all bool, now time.Time) ([]psEntry, error) {
	entries, err := os.ReadDir(boxesDir())
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var out []psEntry
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		dir := filepath.Join(boxesDir(), e.Name())
		st, err := readBoxState(dir)
		if err != nil {
			continue
		}
		if st.Name == "" {
			st.Name = e.Name()
		}
		spec, _ := readSpecOf(dir)
		code, done := readExitCode(dir)
		running := !done && boxAlive(st.PID)
		if !running && !all {
			continue
		}
		state, status, runningFor := statusParts(st, running, code, done, now)
		if phase := boxPhase(dir, st); phase == "created" {
			state, status, runningFor = "created", "Created", "Created"
		}
		var health *psHealth
		if r, err := readHealth(dir); err == nil && r != nil {
			status += healthSuffix(dir)
			health = &psHealth{Status: r.Status, FailingStreak: r.FailingStreak}
		}
		out = append(out, psEntry{
			ID:         boxID(st),
			Names:      st.Name,
			Image:      st.Image,
			ImageID:    st.ImageID,
			Command:    strings.Join(st.Argv, " "),
			CreatedAt:  st.Created.Format("2006-01-02 15:04:05 -0700 MST"),
			RunningFor: runningFor,
			State:      state,
			Status:     status,
			Ports:      portsText(spec.Ports),
			Mounts:     mountsText(spec.Mounts),
			Networks:   netName(spec.Net),
			Labels:     labelsText(spec.Labels),
			Size:       "",
			LocalVols:  "",
			Health:     health,
		})
	}
	return out, nil
}

func netName(net string) string {
	if net == "" {
		return "none"
	}
	return net
}

// imageEntries is the JSON view of the store's images.
func imageEntries() ([]imageEntry, error) {
	dirs, err := os.ReadDir(imagesDir())
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var out []imageEntry
	for _, d := range dirs {
		if !d.IsDir() {
			continue
		}
		own := filepath.Join(imagesDir(), d.Name())
		dir := imageDirResolved(d.Name())
		// A tag has its own ref line next to the alias; the data lives elsewhere.
		ref := readRefLine(own)
		if ref == "" {
			ref = readRefLine(dir)
		}
		repo, tag := splitRefLine(ref)
		digest := readTrimmed(filepath.Join(dir, "manifest-digest"))
		size := dirSize(filepath.Join(dir, "rootfs"))
		created := fileTime(filepath.Join(dir, "image.json"))
		tags := []string{}
		if ref != "" {
			tags = append(tags, ref)
		}
		out = append(out, imageEntry{
			ID:         shortID(digest),
			Repository: repo,
			Tag:        tag,
			RepoTags:   tags,
			Digest:     digest,
			CreatedAt:  created.Format("2006-01-02 15:04:05 -0700 MST"),
			Created:    humanAge(time.Since(created)),
			Size:       humanSize(size),
			Virtual:    humanSize(size),
		})
	}
	return out, nil
}

func readTrimmed(p string) string {
	b, err := os.ReadFile(p)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

func fileTime(p string) time.Time {
	st, err := os.Stat(p)
	if err != nil {
		return time.Time{}
	}
	return st.ModTime()
}

// readRefLine returns "docker.io/library/alpine:3.20" as it was pulled.
func readRefLine(dir string) string {
	return readTrimmed(filepath.Join(dir, "ref"))
}

func splitRefLine(ref string) (repo, tag string) {
	if ref == "" {
		return "<none>", "<none>"
	}
	if i := strings.LastIndexByte(ref, ':'); i > strings.LastIndexByte(ref, '/') {
		return ref[:i], ref[i+1:]
	}
	return ref, "latest"
}

func dirSize(root string) int64 {
	var total int64
	filepath.Walk(root, func(_ string, info os.FileInfo, err error) error {
		if err == nil && info.Mode().IsRegular() {
			total += info.Size()
		}
		return nil
	})
	return total
}

// humanSize is Docker's "8.1MB" style: decimal units, one fraction digit.
func humanSize(n int64) string {
	const unit = 1000.0
	f := float64(n)
	units := []string{"B", "kB", "MB", "GB", "TB"}
	i := 0
	for f >= unit && i < len(units)-1 {
		f /= unit
		i++
	}
	if i == 0 {
		return fmt.Sprintf("%dB", n)
	}
	return fmt.Sprintf("%.1f%s", f, units[i])
}

func humanAge(d time.Duration) string {
	switch {
	case d < time.Minute:
		return "Less than a minute ago"
	case d < time.Hour:
		return fmt.Sprintf("%d minutes ago", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%d hours ago", int(d.Hours()))
	default:
		return fmt.Sprintf("%d days ago", int(d.Hours()/24))
	}
}

// runVersion answers "narwal version" in Docker's two-halves shape when asked
// for JSON, and in one plain line otherwise.
func runVersion(args []string, stdout, stderr *os.File) int {
	jsonOut := false
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "--format" && i+1 < len(args):
			i++
			jsonOut = args[i] == "json"
		case strings.HasPrefix(a, "--format="):
			jsonOut = strings.TrimPrefix(a, "--format=") == "json"
		case len(a) > 1 && strings.HasPrefix(a, "-"):
			fmt.Fprintf(stderr, "narwal version: unknown flag %q (narwal version --help)\n", a)
			return 2
		}
	}
	if !jsonOut {
		fmt.Fprintln(stdout, versionString())
		return 0
	}
	half := versionHalf{Version: version.Get(), Host: version.Host, APIVersion: "1.0",
		GoVersion: runtime.Version(), Os: runtime.GOOS, Arch: runtime.GOARCH}
	return printJSONLine(stdout, versionEntry{Client: half, Server: half})
}
