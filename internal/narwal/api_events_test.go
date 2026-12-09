//go:build linux

package narwal

import "testing"

func TestHealthFlipsFollowsTheRealSequence(t *testing.T) {
	// The sequence observed on a real box: starting, then unhealthy, then back
	// to healthy after the mark is created, then unhealthy again.
	steps := []map[string]string{
		{"abc": "starting"},
		{"abc": "starting"},  // same verdict: no event
		{"abc": "unhealthy"}, // flip 1
		{"abc": "healthy"},   // flip 2
		{"abc": "unhealthy"}, // flip 3
	}
	want := []string{"", "", "unhealthy", "healthy", "unhealthy"}
	var prev map[string]string
	for i, cur := range steps {
		var flips map[string]string
		if prev != nil {
			flips = healthFlips(prev, cur)
		}
		got := ""
		if len(flips) > 1 {
			t.Fatalf("step %d flipped %d boxes", i, len(flips))
		}
		for _, v := range flips {
			got = v
		}
		if got != want[i] {
			t.Fatalf("step %d: flip %q, want %q", i, got, want[i])
		}
		prev = cur
	}

	// A box that appears with a verdict counts as a change; a box whose file
	// disappears has nothing to report.
	if got := healthFlips(map[string]string{}, map[string]string{"neu": "unhealthy"}); got["neu"] != "unhealthy" {
		t.Fatalf("new box not reported: %v", got)
	}
	if got := healthFlips(map[string]string{"alt": "healthy"}, map[string]string{}); len(got) != 0 {
		t.Fatalf("vanished file flipped: %v", got)
	}
}

func TestAPIEventFilterMatchesActionPrefix(t *testing.T) {
	// docker events --filter event=health_status must match
	// "health_status: healthy" - the filter compares the action's name.
	f := apiEventFilters(`{"event":{"health_status":true}}`)
	if !f.allow("health_status: healthy", "container", "abc123", "db") {
		t.Fatal("health_status filter did not match")
	}
	if f.allow("start", "container", "abc123", "db") {
		t.Fatal("health_status filter let start through")
	}
	if !apiEventFilters("").allow("start", "container", "abc", "db") {
		t.Fatal("empty filter refused an event")
	}
	byName := apiEventFilters(`{"container":["db"],"type":["container"]}`)
	if !byName.allow("health_status: healthy", "container", "abc", "db") {
		t.Fatal("container filter did not match the name")
	}
	if byName.allow("health_status: healthy", "container", "abc", "web") {
		t.Fatal("container filter let another box through")
	}
}
