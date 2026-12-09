//go:build linux

package narwal

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestComposeHealthSpecPrefersTheFile(t *testing.T) {
	dir := t.TempDir()
	img := imageConfig{}
	img.Config.Healthcheck = &imageHealthcheck{Test: []string{"CMD-SHELL", "vom-image"}, Interval: 20 * time.Second}
	b, _ := json.Marshal(img)
	if err := os.WriteFile(filepath.Join(dir, "image.json"), b, 0o644); err != nil {
		t.Fatal(err)
	}

	// No entry in the file: the image's own check is used.
	svc := composeService{}
	h := composeHealthSpec(svc, dir)
	if h == nil || h.Test[1] != "vom-image" || h.Interval != 20*time.Second {
		t.Fatalf("image check = %#v", h)
	}

	// An entry replaces the image's entirely, and its duration wins.
	svc.Healthcheck = &composeHealthcheck{Test: []string{"CMD", "probe"}, Interval: "2s", Retries: 1}
	if h := composeHealthSpec(svc, dir); h == nil || h.Test[0] != "CMD" || h.Interval != 2*time.Second || h.Retries != 1 {
		t.Fatalf("file check = %#v", h)
	}

	// disable: true and ["NONE"] switch both off.
	svc.Healthcheck = &composeHealthcheck{Disable: true}
	if h := composeHealthSpec(svc, dir); h != nil {
		t.Fatalf("disabled = %#v", h)
	}
	svc.Healthcheck = &composeHealthcheck{Test: []string{"NONE"}}
	if h := composeHealthSpec(svc, dir); h != nil {
		t.Fatalf("NONE = %#v", h)
	}
	// An image without a check and no entry: nothing to run.
	empty := t.TempDir()
	if h := composeHealthSpec(composeService{}, empty); h != nil {
		t.Fatalf("no check = %#v", h)
	}
}
