//go:build linux

package narwal

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func composeProjectFrom(t *testing.T, body string) *composeProject {
	t.Helper()
	dir := t.TempDir()
	p := filepath.Join(dir, "compose.yaml")
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	proj, err := loadCompose(p)
	if err != nil {
		t.Fatalf("loadCompose: %v", err)
	}
	return proj
}

// Every service runs in the network it names, not in the alphabetically first
// network of the file.
func TestComposeServiceRunsInItsOwnNetwork(t *testing.T) {
	proj := composeProjectFrom(t, `
networks:
  alpha: {}
  beta: {}
services:
  api:
    image: alpine
    networks: [beta]
  worker:
    image: alpine
`)
	ctx := &composeRun{project: proj, netName: "alpha"}
	if got, err := ctx.networkFor("api"); err != nil || got != "beta" {
		t.Fatalf("api runs in %q (err %v), want beta", got, err)
	}
	if got, err := ctx.networkFor("worker"); err != nil || got != "alpha" {
		t.Fatalf("worker runs in %q (err %v), want alpha", got, err)
	}
}

func TestComposeServiceWithTwoNetworksIsRefused(t *testing.T) {
	proj := composeProjectFrom(t, `
networks:
  alpha: {}
  beta: {}
services:
  api:
    image: alpine
    networks: [alpha, beta]
`)
	ctx := &composeRun{project: proj, netName: "alpha"}
	_, err := ctx.networkFor("api")
	if err == nil {
		t.Fatal("a service with two networks was accepted")
	}
	if !strings.Contains(err.Error(), "one interface") {
		t.Fatalf("the refusal does not say why: %v", err)
	}
}

// An external network is somebody else's: up must not invent it, and down must
// not remove it.
func TestExternalNetworkMustAlreadyExist(t *testing.T) {
	proj := composeProjectFrom(t, `
networks:
  shared:
    external: true
services:
  api:
    image: alpine
    networks: [shared]
`)
	root := t.TempDir()
	t.Setenv("NARWAL_ROOT", root)
	ctx := &composeRun{project: proj, netName: "shared"}
	err := ctx.ensureNetworks()
	if err == nil {
		t.Fatal("up invented an external network")
	}
	if !strings.Contains(err.Error(), "external") {
		t.Fatalf("the refusal does not name the external network: %v", err)
	}
	if len(ctx.owned) != 0 {
		t.Fatalf("up claims to own %v", ctx.owned)
	}
}

func TestNetworksToRemoveSkipsExternal(t *testing.T) {
	proj := composeProjectFrom(t, `
networks:
  own: {}
  shared:
    external: true
services:
  api:
    image: alpine
`)
	got := networksToRemove(proj, []string{"own", "shared", "unknown"})
	want := []string{"own", "unknown"}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("networksToRemove = %v, want %v", got, want)
	}
}
