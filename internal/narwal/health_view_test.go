//go:build linux

package narwal

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// writeReport puts a health report next to a seeded box, the way the box's init
// would leave it.
func writeReport(t *testing.T, root, name string, r healthReport) {
	t.Helper()
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "boxes", name, healthFileName), b, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestPSAndInspectShowHealth(t *testing.T) {
	t.Setenv("NARWAL_ROOT", t.TempDir())
	root := storeRoot()
	seedBox(t, root, "sick", nil)
	writeReport(t, root, "sick", healthReport{
		Status: "unhealthy", FailingStreak: 3,
		Log: []healthProbe{{Start: time.Unix(1700000100, 0), End: time.Unix(1700000101, 0), Exit: 1, Output: "kaputt"}},
	})

	entries, err := psEntries(true, time.Unix(1700000200, 0))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("entries = %d", len(entries))
	}
	if !strings.Contains(entries[0].Status, "(unhealthy)") {
		t.Fatalf("status = %q", entries[0].Status)
	}
	if entries[0].Health == nil || entries[0].Health.Status != "unhealthy" || entries[0].Health.FailingStreak != 3 {
		t.Fatalf("health = %#v", entries[0].Health)
	}

	doc, ok := inspectOneBox(filepath.Join(root, "boxes", "sick"), "sick")
	if !ok {
		t.Fatal("inspect returned nothing")
	}
	if doc.State.Health == nil || doc.State.Health.Status != "unhealthy" || len(doc.State.Health.Log) != 1 {
		t.Fatalf("state health = %#v", doc.State.Health)
	}
	if doc.State.Health.Log[0].Output != "kaputt" || doc.State.Health.Log[0].ExitCode != 1 {
		t.Fatalf("log = %#v", doc.State.Health.Log[0])
	}
	// The keys are docker's, because an agent decodes into docker's struct.
	b, _ := json.Marshal(doc)
	for _, key := range []string{`"Health"`, `"Status":"unhealthy"`, `"FailingStreak":3`, `"ExitCode":1`, `"Output":"kaputt"`} {
		if !strings.Contains(string(b), key) {
			t.Fatalf("inspect json misses %s: %s", key, b)
		}
	}

	// A starting box says so in the text, like docker's "(health: starting)".
	writeReport(t, root, "sick", healthReport{Status: "starting"})
	entries, _ = psEntries(true, time.Unix(1700000200, 0))
	if !strings.Contains(entries[0].Status, "(health: starting)") {
		t.Fatalf("starting status = %q", entries[0].Status)
	}

	// The API list reads the same entry, so it carries the same text.
	cs := apiContainers(true, apiContainerFilter{})
	if len(cs) != 1 || !strings.Contains(cs[0].Status, "(health: starting)") {
		t.Fatalf("api containers = %#v", cs)
	}
}

func TestBoxWithoutHealthcheckHasNoHealthField(t *testing.T) {
	t.Setenv("NARWAL_ROOT", t.TempDir())
	root := storeRoot()
	seedBox(t, root, "plain", nil)

	entries, err := psEntries(true, time.Unix(1700000200, 0))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Health != nil {
		t.Fatalf("plain box = %#v", entries)
	}
	if strings.Contains(entries[0].Status, "healthy") || strings.Contains(entries[0].Status, "health:") {
		t.Fatalf("plain status = %q", entries[0].Status)
	}
	doc, _ := inspectOneBox(filepath.Join(root, "boxes", "plain"), "plain")
	if doc.State.Health != nil {
		t.Fatalf("plain inspect health = %#v", doc.State.Health)
	}
	b, _ := json.Marshal(doc)
	if strings.Contains(string(b), `"Health"`) {
		t.Fatalf("plain inspect json has Health: %s", b)
	}
}
