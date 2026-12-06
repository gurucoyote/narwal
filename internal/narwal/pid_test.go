//go:build linux

package narwal

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// A pid in status.json is not an identity. These tests use a real helper
// process and a fake box directory: the recycled-pid case must leave the
// stranger alone, the real case must still stop the box.

// startHelper runs this test binary as the stand-in for a box process. A shell
// would be the obvious helper, but dash rewrites its own argv, and the point of
// the test is exactly what /proc tells about argv.
func startHelper(t *testing.T, args ...string) *exec.Cmd {
	t.Helper()
	cmd := exec.Command(os.Args[0], append([]string{"-test.run=TestBoxHelperProcess"}, args...)...)
	cmd.Env = append(os.Environ(), "NARWAL_TEST_HELPER=1")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cmd.Process.Kill()
		cmd.Wait()
	})
	return cmd
}

// TestBoxHelperProcess is a process to look at, not a test: it only acts when
// startHelper spawned it.
func TestBoxHelperProcess(t *testing.T) {
	if os.Getenv("NARWAL_TEST_HELPER") != "1" {
		return
	}
	time.Sleep(30 * time.Second)
	os.Exit(0)
}

// helperAlive asks the same question boxAlive asks: kill(pid, 0) still answers
// for a zombie, so the /proc state is what decides.
func helperAlive(cmd *exec.Cmd) bool {
	return boxAlive(cmd.Process.Pid)
}

func fakeBox(t *testing.T, name string, pid int, withExit bool) string {
	t.Helper()
	root := t.TempDir()
	t.Setenv("NARWAL_ROOT", root)
	dir := filepath.Join(root, "boxes", name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := writeBoxState(dir, boxState{Name: name, ID: "test", PID: pid, Image: "alpine"}); err != nil {
		t.Fatal(err)
	}
	if withExit {
		if err := os.WriteFile(filepath.Join(dir, "exit"), []byte("0\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestBoxIsProcessUsesCmdline(t *testing.T) {
	dir := t.TempDir()
	cmd := startHelper(t, dir)
	if !boxIsProcess(cmd.Process.Pid, dir) {
		t.Fatal("boxIsProcess did not recognise the process that carries the dir in argv")
	}
	if boxIsProcess(cmd.Process.Pid, dir+"/other") {
		t.Fatal("boxIsProcess matched a different directory")
	}
	if boxIsProcess(os.Getpid(), dir) {
		t.Fatal("boxIsProcess matched this test process")
	}
}

func TestRunStopLeavesRecycledPidAlone(t *testing.T) {
	// The box wrote its exit code, so the pid in status.json belongs to a
	// process the kernel handed the number to again.
	helper := startHelper(t)
	fakeBox(t, "ended", helper.Process.Pid, true)
	if code := runStop([]string{"ended"}, os.Stdout, os.Stderr, false); code != 0 {
		t.Fatalf("runStop returned %d, want 0", code)
	}
	time.Sleep(100 * time.Millisecond)
	if !helperAlive(helper) {
		t.Fatal("runStop killed a process that only reused the box's pid")
	}
}

func TestRunStopRemovesBoxWithStalePid(t *testing.T) {
	helper := startHelper(t)
	dir := fakeBox(t, "running", helper.Process.Pid, false)
	// No exit file, but the pid does not carry the box directory either: the
	// box is gone and the number was reused. rm must clean up and not signal.
	if code := runStop([]string{"running"}, os.Stdout, os.Stderr, true); code != 0 {
		t.Fatalf("runStop returned %d, want 0", code)
	}
	if !helperAlive(helper) {
		t.Fatal("runStop signalled a process that is not the box")
	}
	if _, err := os.Stat(dir); err == nil {
		t.Fatal("runStop did not remove the box directory")
	}
}
