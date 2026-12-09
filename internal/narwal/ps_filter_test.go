//go:build linux

package narwal

import (
	"strings"
	"testing"
)

func TestPSFilterParsesAndRefuses(t *testing.T) {
	var f psFilter
	if err := f.add("label=compose.project=x"); err != nil {
		t.Fatal(err)
	}
	if err := f.add("health=unhealthy"); err != nil {
		t.Fatal(err)
	}
	if err := f.add("status=running"); err != nil {
		t.Fatal(err)
	}
	if err := f.add("health=healthy"); err != nil {
		t.Fatal(err)
	}
	if len(f.labels) != 1 || len(f.health) != 2 || len(f.status) != 1 {
		t.Fatalf("filter = %#v", f)
	}
	// A bare word stays a label key, as it was before.
	var bare psFilter
	if err := bare.add("team"); err != nil || len(bare.labels) != 1 || bare.labels[0] != "team" {
		t.Fatalf("bare = %#v, %v", bare, err)
	}

	// Everything else is refused with the reason, never read as a label.
	for _, bad := range []string{"health=kaputt", "status=kaputt", "foo=bar", "label=", ""} {
		var g psFilter
		err := g.add(bad)
		if err == nil {
			t.Fatalf("%q was accepted", bad)
		}
		if bad == "health=kaputt" && !strings.Contains(err.Error(), "healthy, unhealthy, starting or none") {
			t.Fatalf("health message = %q", err)
		}
		if bad == "foo=bar" && !strings.Contains(err.Error(), "not supported") {
			t.Fatalf("unknown message = %q", err)
		}
	}
}

func TestPSFilterMatches(t *testing.T) {
	healthy := psEntry{State: "running", Labels: "a=1", Health: &psHealth{Status: "healthy"}}
	sick := psEntry{State: "running", Labels: "a=1,b=2", Health: &psHealth{Status: "unhealthy"}}
	plain := psEntry{State: "exited", Labels: "a=1"}
	all := []psEntry{healthy, sick, plain}

	run := func(specs ...string) []string {
		var f psFilter
		for _, s := range specs {
			if err := f.add(s); err != nil {
				t.Fatal(err)
			}
		}
		var out []string
		for _, e := range all {
			if f.match(e) {
				h := "none"
				if e.Health != nil {
					h = e.Health.Status
				}
				out = append(out, e.State+"/"+h)
			}
		}
		return out
	}

	if got := run("health=unhealthy"); len(got) != 1 || got[0] != "running/unhealthy" {
		t.Fatalf("health=unhealthy -> %v", got)
	}
	// "none" is a box without a healthcheck, the exited one here.
	if got := run("health=none"); len(got) != 1 || got[0] != "exited/none" {
		t.Fatalf("health=none -> %v", got)
	}
	// Values of one key are ORed.
	if got := run("health=healthy", "health=unhealthy"); len(got) != 2 {
		t.Fatalf("health OR -> %v", got)
	}
	// Keys are ANDed: status=running leaves the exited box out.
	if got := run("status=running", "health=none"); len(got) != 0 {
		t.Fatalf("status AND health -> %v", got)
	}
	if got := run("status=exited", "label=a=1"); len(got) != 1 || got[0] != "exited/none" {
		t.Fatalf("status+label -> %v", got)
	}
}

func TestAPIContainerFiltersReadHealthAndStatus(t *testing.T) {
	f := apiContainerFilters(`{"health":{"unhealthy":true},"status":["running"]}`)
	if len(f.health) != 1 || f.health[0] != "unhealthy" || len(f.status) != 1 || f.status[0] != "running" {
		t.Fatalf("filters = %#v", f)
	}
}
