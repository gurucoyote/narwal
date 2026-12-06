//go:build linux

package narwal

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fixture points the resolver at a passwd and group file of its own: inside a
// box these are the image's files, and the test must not read the host's.
func fixture(t *testing.T, passwd, group string) {
	t.Helper()
	dir := t.TempDir()
	p := filepath.Join(dir, "passwd")
	g := filepath.Join(dir, "group")
	if err := os.WriteFile(p, []byte(passwd), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(g, []byte(group), 0o644); err != nil {
		t.Fatal(err)
	}
	oldP, oldG := passwdPath, groupPath
	passwdPath, groupPath = p, g
	t.Cleanup(func() { passwdPath, groupPath = oldP, oldG })
}

const testPasswd = `root:x:0:0:root:/root:/bin/sh
app:x:1000:2000:App:/home/app:/bin/sh
`

const testGroup = `root:x:0:
app:x:2000:
wheel:x:10:app
`

func TestResolveUserIDs(t *testing.T) {
	fixture(t, testPasswd, testGroup)
	cases := []struct {
		spec     string
		uid, gid uint32
	}{
		{"", 0, 0},
		{"1000:1000", 1000, 1000},
		{"1000", 1000, 2000},  // primary group comes from the image's passwd
		{"4242", 4242, 4242},  // an id nobody owns keeps its own number
		{"app", 1000, 2000},   // by name
		{"app:root", 1000, 0}, // by group name
		{"root", 0, 0},
	}
	for _, c := range cases {
		got, err := resolveUser("", c.spec)
		if err != nil {
			t.Errorf("resolveUser(%q): %v", c.spec, err)
			continue
		}
		if got.UID != c.uid || got.GID != c.gid {
			t.Errorf("resolveUser(%q) = %d:%d, want %d:%d", c.spec, got.UID, got.GID, c.uid, c.gid)
		}
	}
}

func TestResolveUserSupplementaryGroups(t *testing.T) {
	fixture(t, testPasswd, testGroup)
	got, err := resolveUser("", "app")
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, g := range got.Groups {
		if g == 10 {
			found = true
		}
	}
	if !found {
		t.Fatalf("groups of app are %v; wheel (10) is missing", got.Groups)
	}
	if got.Groups[0] != 2000 {
		t.Fatalf("primary group is %d, want 2000 first", got.Groups[0])
	}
}

// A name that is not in the image must not end up as root.
func TestResolveUserRefusesUnknownName(t *testing.T) {
	fixture(t, testPasswd, testGroup)
	_, err := resolveUser("", "nginx")
	if err == nil {
		t.Fatal("an unknown name was accepted")
	}
	if !strings.Contains(err.Error(), "numeric") {
		t.Fatalf("the refusal does not point at the numeric id: %v", err)
	}
}

func TestResolveUserRefusesEmptyParts(t *testing.T) {
	fixture(t, testPasswd, testGroup)
	for _, spec := range []string{"1000:", ":1000", "app:"} {
		if _, err := resolveUser("", spec); err == nil {
			t.Errorf("resolveUser(%q) was accepted", spec)
		}
	}
}

// Without /etc/passwd a name cannot be resolved, and the answer is an error,
// not root.
func TestResolveUserWithoutPasswd(t *testing.T) {
	dir := t.TempDir()
	oldP, oldG := passwdPath, groupPath
	passwdPath, groupPath = filepath.Join(dir, "missing"), filepath.Join(dir, "missing")
	t.Cleanup(func() { passwdPath, groupPath = oldP, oldG })
	if _, err := resolveUser("", "app"); err == nil {
		t.Fatal("a name was resolved without /etc/passwd")
	}
	if got, err := resolveUser("", "1000:1000"); err != nil || got.UID != 1000 {
		t.Fatalf("a numeric id needed /etc/passwd: %v", err)
	}
}
