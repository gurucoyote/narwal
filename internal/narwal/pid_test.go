//go:build linux

package narwal

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// A pid in status.json is not an identity: the kernel hands numbers out again.
// The box's init carries its own directory in argv, so that is what runStop and
// stopPasta check before signalling anything.

func TestBoxIsProcessUsesCmdline(t *testing.T) {
	// argv[0] of this very process is a string that really stands in its
	// command line; a directory that is not there must not match.
	if !boxIsProcess(os.Getpid(), os.Args[0]) {
		t.Fatalf("boxIsProcess did not recognise own argv[0] %q", os.Args[0])
	}
	if boxIsProcess(os.Getpid(), "/nonexistent/box/dir") {
		t.Fatal("boxIsProcess matched a directory that is not in the command line")
	}
	if boxIsProcess(0, os.Args[0]) || boxIsProcess(-1, os.Args[0]) {
		t.Fatal("boxIsProcess accepted a pid that cannot exist")
	}
	if boxIsProcess(os.Getpid()+1000000, os.Args[0]) {
		t.Fatal("boxIsProcess accepted a pid without a process")
	}
}

// startHelper is a stand-in for a stranger: alive, but not this box.
func startHelper(t *testing.T) *exec.Cmd {
	t.Helper()
	cmd := exec.Command("sleep", "30")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cmd.Process.Kill()
		cmd.Wait()
	})
	return cmd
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
