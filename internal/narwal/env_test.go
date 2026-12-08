//go:build linux

package narwal

import (
	"sort"
	"strings"
	"testing"
)

// The names a helper keeps are the store location, the home and PATH - and
// nothing that looks like a secret. The guard matters because /proc/1/environ
// is readable from inside the box (measured 08.12.2026: CALDAV_PASSWORD sat
// there; kern closed the same leak in 0.62.0).
func TestInitEnvKeepsOnlyWhatAHelperNeeds(t *testing.T) {
	for _, k := range []string{"PATH", "HOME", "NARWAL_ROOT"} {
		t.Setenv(k, "/probe/"+k)
	}
	for _, k := range []string{"CALDAV_PASSWORD", "GH_TOKEN", "AWS_SECRET_ACCESS_KEY", "GITHUB_TOKEN"} {
		t.Setenv(k, "secret")
	}
	got := initEnv()
	sort.Strings(got)
	for _, kv := range got {
		name, _, _ := strings.Cut(kv, "=")
		switch name {
		case "PATH", "HOME", "NARWAL_ROOT", "XDG_CACHE_HOME", "AKMESH_PASTA_DEBUG":
		default:
			t.Errorf("%s reached the helper's environment", name)
		}
	}
	if len(got) != 3 {
		t.Errorf("initEnv() = %v, want exactly the three set variables", got)
	}
}

// An unset variable must not appear as an empty one: a helper that checks for
// "set" must see it unset.
func TestInitEnvSkipsUnsetNames(t *testing.T) {
	t.Setenv("PATH", "/bin")
	got := initEnv()
	for _, kv := range got {
		if strings.HasPrefix(kv, "NARWAL_ROOT=") {
			t.Errorf("NARWAL_ROOT appeared although it is unset: %v", got)
		}
	}
}
