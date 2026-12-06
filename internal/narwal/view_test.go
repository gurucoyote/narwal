//go:build linux

package narwal

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// newStore points the store at a fresh directory for one test.
func newStore(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	t.Setenv("NARWAL_ROOT", root)
	return root
}

// seedImage writes the minimum an image needs for images, inspect and run:
// a rootfs, the config, the digest and the reference as it was pulled.
func seedImage(t *testing.T, key, ref, digest string) string {
	t.Helper()
	dir := imageDir(key)
	if err := os.MkdirAll(filepath.Join(dir, "rootfs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "image.json"),
		[]byte(`{"architecture":"amd64","os":"linux","config":{"Env":["A=1"],"Cmd":["/bin/sh"]}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "manifest-digest"), []byte(digest+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "ref"), []byte(ref+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

// seedTag writes what "narwal tag" writes: an alias to the data's key plus
// the reference as the caller typed it.
func seedTag(t *testing.T, key, dataKey, ref string) {
	t.Helper()
	dir := imageDir(key)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "alias"), []byte(dataKey+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "ref"), []byte(ref+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestSplitRefLine pins how a stored "registry/repo:tag" line is cut for the
// images table. The registry port is the case a naive LastIndexByte(':') gets
// wrong: "localhost:5000/app" must not come out as repo "localhost" and tag
// "5000/app", because then images prints a repository that does not exist.
func TestSplitRefLine(t *testing.T) {
	cases := []struct {
		in       string
		repo, tg string
	}{
		{"docker.io/library/alpine:3.20", "docker.io/library/alpine", "3.20"},
		{"localhost:5000/app", "localhost:5000/app", "latest"},
		{"ghcr.io/owner/app:1.2", "ghcr.io/owner/app", "1.2"},
		{"alpine", "alpine", "latest"},
		{"", "<none>", "<none>"},
	}
	for _, c := range cases {
		repo, tag := splitRefLine(c.in)
		if repo != c.repo || tag != c.tg {
			t.Errorf("splitRefLine(%q) = (%q, %q), want (%q, %q)", c.in, repo, tag, c.repo, c.tg)
		}
	}
}

// TestHumanSizeIsDecimal: Docker prints decimal units ("8.1MB"), and an agent
// comparing the number against docker images must see the same unit.
func TestHumanSizeIsDecimal(t *testing.T) {
	cases := []struct {
		in   int64
		want string
	}{
		{0, "0B"},
		{999, "999B"},
		{1000, "1.0kB"},
		{1500, "1.5kB"},
		{1000000, "1.0MB"},
		{1500000000, "1.5GB"},
	}
	for _, c := range cases {
		if got := humanSize(c.in); got != c.want {
			t.Errorf("humanSize(%d) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestHumanAgeBuckets(t *testing.T) {
	cases := []struct {
		in   time.Duration
		want string
	}{
		{30 * time.Second, "Less than a minute ago"},
		{5 * time.Minute, "5 minutes ago"},
		{3 * time.Hour, "3 hours ago"},
		{49 * time.Hour, "2 days ago"},
	}
	for _, c := range cases {
		if got := humanAge(c.in); got != c.want {
			t.Errorf("humanAge(%v) = %q, want %q", c.in, got, c.want)
		}
	}
}

// TestStatusPartsUsesGivenNow: ps is the command an agent parses for state, so
// the "Up ..." and "Exited (N) ..." text has to come from a known age, not
// from whatever time.Now says while the test runs.
func TestStatusPartsUsesGivenNow(t *testing.T) {
	created := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	now := created.Add(90 * time.Second)

	state, status, runningFor := statusParts(boxState{Created: created}, true, 0, false, now)
	if state != "running" || status != "Up 1m30s" || runningFor != "1m30s" {
		t.Errorf("running: (%q, %q, %q)", state, status, runningFor)
	}

	state, status, runningFor = statusParts(boxState{Created: created}, false, 7, true, now)
	if state != "exited" || status != "Exited (7) 1m30s ago" || runningFor != "Exited" {
		t.Errorf("exited: (%q, %q, %q)", state, status, runningFor)
	}

	// A box that ended in the same second carries no "ago" - docker prints
	// "Exited (7)" there, and "0s ago" reads like a bug.
	_, status, _ = statusParts(boxState{Created: created}, false, 7, true, created)
	if status != "Exited (7)" {
		t.Errorf("exited at age 0: %q", status)
	}
}

// TestTagIsOneImageWithTwoNames pins the claim the live compat suite makes
// against a real pull: tagging must not copy the tree, and both names must
// report the same image ID, because the ID comes from the digest.
func TestTagIsOneImageWithTwoNames(t *testing.T) {
	newStore(t)
	digest := "sha256:deadbeef"
	seedImage(t, "docker_io_library_alpine_3_20", "alpine:3.20", digest)
	seedTag(t, "example_local_bat_alias_1", "docker_io_library_alpine_3_20", "bat/alias:1")

	entries, err := imageEntries()
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]imageEntry{}
	for _, e := range entries {
		got[e.Repository+":"+e.Tag] = e
	}
	if len(entries) != 2 {
		t.Fatalf("images shows %d entries, want 2: %+v", len(entries), entries)
	}
	orig, ok := got["alpine:3.20"]
	if !ok {
		t.Fatalf("the original name is missing from images: %+v", got)
	}
	tagged, ok := got["bat/alias:1"]
	if !ok {
		t.Fatalf("the tag is missing from images: %+v", got)
	}
	if orig.ID == "" || tagged.ID != orig.ID {
		t.Errorf("IDs differ: %q and %q - a tag must share the image ID", orig.ID, tagged.ID)
	}
	if tagged.Digest != digest || tagged.Size == "" {
		t.Errorf("a tagged row lost digest or size: %+v", tagged)
	}
}

// TestInspectImageFollowsTagAlias: a reader that opens imageDir(key) directly
// sees an empty directory and reports "no such image". Every reader has to
// resolve the alias, and inspect is one of them.
func TestInspectImageFollowsTagAlias(t *testing.T) {
	newStore(t)
	digest := "sha256:cafe"
	seedImage(t, "docker_io_library_alpine_3_20", "alpine:3.20", digest)
	seedTag(t, "example_local_bat_alias_1", "docker_io_library_alpine_3_20", "bat/alias:1")

	r, err := parseRef("bat/alias:1")
	if err != nil {
		t.Fatal(err)
	}
	// The tag's directory is the key of the name as typed; parseRef fills the
	// default registry, so build it from the parsed form, not by hand.
	seedTag(t, r.key(), "docker_io_library_alpine_3_20", "bat/alias:1")

	if got, want := imageDirResolved(r.key()), imageDir("docker_io_library_alpine_3_20"); got != want {
		t.Fatalf("imageDirResolved = %q, want %q", got, want)
	}
	doc, ok := inspectOneImage(r)
	if !ok {
		t.Fatal("inspect could not read a tagged image")
	}
	if doc.ID != shortID(digest) || doc.Digest != digest {
		t.Errorf("inspect of a tag: ID %q digest %q", doc.ID, doc.Digest)
	}
	if len(doc.RepoTags) != 1 || doc.RepoTags[0] != "bat/alias:1" {
		t.Errorf("inspect of a tag reports RepoTags %v", doc.RepoTags)
	}
	if doc.Config.Env[0] != "A=1" {
		t.Errorf("inspect of a tag did not read the config: %+v", doc.Config)
	}
}

// TestInspectBoxReportsMountsAndExit pins the fields an agent reads instead of
// running docker inspect: the state pair, the exit code from the box's file,
// and a read-only mount that is really reported as read-only.
func TestInspectBoxReportsMountsAndExit(t *testing.T) {
	newStore(t)
	dir := boxDir("probe")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	created := time.Date(2026, 12, 3, 9, 30, 0, 0, time.UTC)
	spec := runSpec{
		Rootfs: "/img/rootfs", BoxDir: dir,
		Argv: []string{"/bin/sh", "-c", "exit 7"}, Env: []string{"A=1"},
		Cwd: "/work", Hostname: "probe", Net: "none",
		Mounts: []mountSpec{
			{Src: "/tmp/a", Dst: "/data", ReadOnly: true},
			{Src: "/tmp/b", Dst: "/rw"},
		},
	}
	if err := writeSpec(dir, spec); err != nil {
		t.Fatal(err)
	}
	if err := writeBoxState(dir, boxState{Name: "probe", ID: "abc", PID: 0, Image: "alpine",
		Argv: []string{"/bin/sh", "-c", "exit 7"}, Created: created}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "exit"), []byte("7\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	doc, ok := inspectOneBox(dir, "probe")
	if !ok {
		t.Fatal("inspectOneBox refused a box with a status file")
	}
	if doc.Name != "/probe" {
		t.Errorf("Name = %q, want /probe", doc.Name)
	}
	if doc.State.Status != "exited" || doc.State.Running || doc.State.Pid != 0 || doc.State.ExitCode != 7 {
		t.Errorf("State = %+v", doc.State)
	}
	if doc.Path != "/bin/sh" || len(doc.Args) != 2 || doc.Args[1] != "exit 7" {
		t.Errorf("Path/Args = %q %v", doc.Path, doc.Args)
	}
	if doc.Network.NetworkMode != "none" {
		t.Errorf("NetworkMode = %q", doc.Network.NetworkMode)
	}
	if len(doc.Mounts) != 2 {
		t.Fatalf("Mounts = %+v", doc.Mounts)
	}
	if m := doc.Mounts[0]; m.Mode != "ro" || m.RW || m.Type != "bind" || m.Destination != "/data" {
		t.Errorf("the read-only mount is reported as %+v", m)
	}
	if m := doc.Mounts[1]; m.Mode != "rw" || !m.RW {
		t.Errorf("the writable mount is reported as %+v", m)
	}
	if doc.Config.Hostname != "probe" || doc.Config.WorkingDir != "/work" || doc.Config.Env[0] != "A=1" {
		t.Errorf("Config = %+v", doc.Config)
	}
}

// devnull hands a test the file the command functions expect.
func devnull(t *testing.T) *os.File {
	t.Helper()
	f, err := os.OpenFile(os.DevNull, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	return f
}

// TestRunRejectsWhatItCannotDo: the refusals are the contract an agent relies
// on when it guesses a flag. Exit 2 for a bad invocation, exit 1 for a box it
// cannot start - and a net mode the tool does not implement is refused with a
// message that names what is allowed, never silently downgraded.
func TestRunRejectsWhatItCannotDo(t *testing.T) {
	newStore(t)
	cases := []struct {
		name string
		args []string
		nil  bool
		want string
	}{
		{"unsupported net", []string{"--net", "quatsch", "alpine"}, false, "none, host, boxnet or pasta"},
		{"unknown flag", []string{"--bogus", "alpine"}, false, "unknown flag"},
		{"no image", nil, false, "name an image or pass --rootfs"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			errFile, err := os.OpenFile(filepath.Join(t.TempDir(), "stderr"), os.O_CREATE|os.O_RDWR, 0o600)
			if err != nil {
				t.Fatal(err)
			}
			defer errFile.Close()
			if got := runRun(c.args, nil, devnull(t), errFile); got != 2 {
				t.Fatalf("exit = %d, want 2", got)
			}
			b, _ := os.ReadFile(errFile.Name())
			if !strings.Contains(string(b), c.want) {
				t.Errorf("stderr %q does not name %q", string(b), c.want)
			}
		})
	}
}

// portsText is what docker ps prints in the PORTS column; the form matters
// because an agent reads the column, not the spec file.
func TestPortsText(t *testing.T) {
	cases := []struct {
		in   []string
		want string
	}{
		{nil, ""},
		{[]string{"8080:80"}, "0.0.0.0:8080->80/tcp"},
		{[]string{"18082:80", "5353:53"}, "0.0.0.0:18082->80/tcp,0.0.0.0:5353->53/tcp"},
		{[]string{"kaputt"}, ""},
	}
	for _, c := range cases {
		if got := portsText(c.in); got != c.want {
			t.Errorf("portsText(%v) = %q, want %q", c.in, got, c.want)
		}
	}
}
