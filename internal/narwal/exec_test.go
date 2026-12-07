//go:build linux

package narwal

import (
	"strings"
	"testing"
)

// An unprivileged caller enters through the user namespace it owns; without
// --preserve-credentials nsenter calls setgroups, which that namespace forbids.
func TestNsenterJoinsForANormalUser(t *testing.T) {
	got := strings.Join(nsenterJoins(1000), " ")
	want := "-U --preserve-credentials -m -u -i -p -n"
	if got != want {
		t.Errorf("joins = %q, want %q", got, want)
	}
}

// Root joins the user namespace without that flag: there setgroups is allowed
// and clearing the groups is the point.
func TestNsenterJoinsForRoot(t *testing.T) {
	got := strings.Join(nsenterJoins(0), " ")
	want := "-U -m -u -i -p -n"
	if got != want {
		t.Errorf("joins = %q, want %q", got, want)
	}
}

// BusyBox nsenter chdir's before the joins, so the path has to resolve the
// box's directory from the host's side.
func TestBoxCwdResolvesThroughProc(t *testing.T) {
	if got := boxCwdOf(42, "/d"); got != "/proc/42/root/d" {
		t.Errorf("boxCwdOf(42, /d) = %q", got)
	}
	if got := boxCwdOf(42, ""); got != "/proc/42/root/" {
		t.Errorf("boxCwdOf(42, \"\") = %q", got)
	}
}
