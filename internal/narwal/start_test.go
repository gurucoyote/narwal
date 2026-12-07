//go:build linux

package narwal

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// stubEUID decides which side of the root check the test runs: the mappings
// differ by that, and CI does not run as root.
func stubEUID(t *testing.T, euid int) {
	t.Helper()
	old := geteuid
	geteuid = func() int { return euid }
	t.Cleanup(func() { geteuid = old })
}

func gidMapOf(m []syscall.SysProcIDMap) []uint32 {
	out := make([]uint32, 0, len(m))
	for _, e := range m {
		out = append(out, uint32(e.ContainerID))
	}
	return out
}

func containsID(ids []uint32, want uint32) bool {
	for _, id := range ids {
		if id == want {
			return true
		}
	}
	return false
}

// A root host writes the mapping itself, so the box may clear the groups it
// inherited from the caller - that is narwal-88t, and the child needs "allow"
// in /proc/self/setgroups to do it.
func TestRootHostMayClearGroups(t *testing.T) {
	stubEUID(t, 0)
	_, _, setgroups, err := userNamespaceMappings(runSpec{})
	if err != nil {
		t.Fatalf("userNamespaceMappings: %v", err)
	}
	if !setgroups {
		t.Fatal("a root host must allow setgroups, or the box keeps the caller's groups")
	}
}

// The unprivileged single mapping must leave it false: the kernel refuses to
// write gid_map otherwise.
func TestUnprivilegedSingleMappingForbidsSetgroups(t *testing.T) {
	stubEUID(t, 1000)
	_, _, setgroups, err := userNamespaceMappings(runSpec{})
	if err != nil {
		t.Fatalf("userNamespaceMappings: %v", err)
	}
	if setgroups {
		t.Fatal("an unprivileged mapping must not ask for setgroups")
	}
}

// Every group of the account has to be in the gid map, or setgroups fails with
// EINVAL when the box applies them (narwal-ley).
func TestRootHostMapsTheAccountGroups(t *testing.T) {
	stubEUID(t, 0)
	_, gidMap, _, err := userNamespaceMappings(runSpec{User: "app", UID: 1000, GID: 2000, Groups: []uint32{2000, 10, 10, 0}})
	if err != nil {
		t.Fatalf("userNamespaceMappings: %v", err)
	}
	got := gidMapOf(gidMap)
	for _, want := range []uint32{0, 2000, 10} {
		if !containsID(got, want) {
			t.Errorf("gid %d missing from the map %v", want, got)
		}
	}
	if len(got) != 3 {
		t.Errorf("gid map %v should hold 0, 2000 and 10 once each", got)
	}
}

// Without root, a user other than root has no id to give.
func TestUnprivilegedNamedUserIsRefused(t *testing.T) {
	stubEUID(t, 1000)
	_, _, _, err := userNamespaceMappings(runSpec{User: "4321", UID: 4321, GID: 4321})
	if err == nil {
		t.Fatal("a named user in an unprivileged namespace must be refused")
	}
	if !strings.Contains(err.Error(), "needs root on the host") {
		t.Errorf("error should name the reason, got %q", err)
	}
}

// The kernel says "allow" when the parent could write the whole map, "deny"
// for the unprivileged single mapping, and old kernels have no such file.
func TestSetgroupsAllowed(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	if !setgroupsAllowed(write("allow", "allow\n")) {
		t.Error("allow must be read as allowed")
	}
	if setgroupsAllowed(write("deny", "deny\n")) {
		t.Error("deny must not be read as allowed")
	}
	if setgroupsAllowed(filepath.Join(dir, "missing")) {
		t.Error("a missing file (kernel before 3.19) leaves nothing to clear")
	}
}
