//go:build linux

package narwal

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestHealthDecision(t *testing.T) {
	// A fresh box that fails stays "starting" until the retries are used up.
	status, streak := "starting", 0
	for i := 0; i < 2; i++ {
		status, streak = healthDecision(status, 1, streak, 3, false)
		if status != "starting" || streak != i+1 {
			t.Fatalf("fail %d: %q streak %d", i+1, status, streak)
		}
	}
	status, streak = healthDecision(status, 1, streak, 3, false)
	if status != "unhealthy" || streak != 3 {
		t.Fatalf("third fail: %q streak %d", status, streak)
	}

	// A success resets the streak and the verdict.
	if status, streak = healthDecision(status, 0, streak, 3, false); status != "healthy" || streak != 0 {
		t.Fatalf("success: %q streak %d", status, streak)
	}

	// During the start period a failure changes nothing at all.
	if status, _ = healthDecision("starting", 1, 2, 3, true); status != "starting" {
		t.Fatalf("start period: %q", status)
	}
	// A healthy box keeps "healthy" until the retries are used up.
	status, streak = "healthy", 0
	status, streak = healthDecision(status, 1, streak, 3, false)
	if status != "healthy" || streak != 1 {
		t.Fatalf("one fail after healthy: %q streak %d", status, streak)
	}
}

func TestProbeArgvKeepsTheForm(t *testing.T) {
	if got := probeArgv([]string{"CMD-SHELL", "a && b"}); !reflect.DeepEqual(got, []string{"/bin/sh", "-c", "a && b"}) {
		t.Fatalf("CMD-SHELL = %#v", got)
	}
	if got := probeArgv([]string{"CMD", "pg_isready", "-U", "db"}); !reflect.DeepEqual(got, []string{"pg_isready", "-U", "db"}) {
		t.Fatalf("CMD = %#v", got)
	}
	// The bare form docker also accepts is passed through unchanged.
	if got := probeArgv([]string{"true"}); !reflect.DeepEqual(got, []string{"true"}) {
		t.Fatalf("bare = %#v", got)
	}
}

func TestHealthFileIsWrittenThroughTheDirFD(t *testing.T) {
	dir := t.TempDir()
	fd, err := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(fd)
	if err := writeHealthFile(fd, healthReport{Status: "starting"}); err != nil {
		t.Fatal(err)
	}
	r, err := readHealth(dir)
	if err != nil || r.Status != "starting" {
		t.Fatalf("first = %#v, %v", r, err)
	}
	// The second write replaces the first, and the temporary file is gone.
	probe := healthProbe{Start: time.Now(), End: time.Now(), Exit: 1, Output: "kaputt"}
	if err := writeHealthFile(fd, healthReport{Status: "unhealthy", FailingStreak: 3, Log: []healthProbe{probe}}); err != nil {
		t.Fatal(err)
	}
	r, err = readHealth(dir)
	if err != nil || r.Status != "unhealthy" || r.FailingStreak != 3 || len(r.Log) != 1 || r.Log[0].Output != "kaputt" {
		t.Fatalf("second = %#v, %v", r, err)
	}
	if _, err := os.Stat(filepath.Join(dir, healthFileName+".tmp")); !os.IsNotExist(err) {
		t.Fatalf("temporary file left behind: %v", err)
	}
	// No healthfile means no check, and that is not an error to the reader.
	if r, err := readHealth(t.TempDir()); err == nil || r != nil {
		t.Fatalf("missing file = %#v, %v", r, err)
	}
}

func TestCapWriterDropsTheRest(t *testing.T) {
	w := &capWriter{}
	long := make([]byte, 1000)
	for i := range long {
		long[i] = 'x'
	}
	if n, err := w.Write(long); n != len(long) || err != nil {
		t.Fatalf("Write = %d, %v", n, err)
	}
	if got := len(w.String()); got != maxProbeOutput {
		t.Fatalf("kept %d bytes, want %d", got, maxProbeOutput)
	}
}
