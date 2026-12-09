//go:build linux

package narwal

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// The health report lives next to the box's state, on the host side of the
// box. The init writes it through a directory fd it opened before the pivot;
// ps, inspect and the API read it as a plain file.
const healthFileName = "health.json"

// healthProbe is one run of the check, the shape docker keeps in State.Health.
type healthProbe struct {
	Start  time.Time `json:"start"`
	End    time.Time `json:"end"`
	Exit   int       `json:"exit"`
	Output string    `json:"output,omitempty"`
}

// healthReport is the whole file: the current verdict and the last few probes.
type healthReport struct {
	Status        string        `json:"status"`
	FailingStreak int           `json:"failing_streak"`
	Log           []healthProbe `json:"log"`
}

// maxHealthLog is how many probes are kept; docker keeps five too, and a
// reader only needs the recent history.
const maxHealthLog = 5

// maxProbeOutput caps what one probe may leave behind. A check that prints its
// whole log would otherwise grow this file without bound.
const maxProbeOutput = 256

// healthSuffix is Docker's addition to the status text: " (healthy)",
// " (unhealthy)" or " (health: starting)". No report means no suffix - a box
// without a healthcheck must not pretend to have one.
func healthSuffix(dir string) string {
	r, err := readHealth(dir)
	if err != nil || r == nil {
		return ""
	}
	switch r.Status {
	case "healthy":
		return " (healthy)"
	case "unhealthy":
		return " (unhealthy)"
	case "starting":
		return " (health: starting)"
	}
	return ""
}

// readHealth is the reader's side, used by ps, inspect and the API. A missing
// file means "this box has no healthcheck", which is not an error.
func readHealth(dir string) (*healthReport, error) {
	b, err := os.ReadFile(filepath.Join(dir, healthFileName))
	if err != nil {
		return nil, err
	}
	var r healthReport
	if err := json.Unmarshal(b, &r); err != nil {
		return nil, err
	}
	return &r, nil
}

// writeHealthFile replaces the report through the directory fd: the write goes
// to a temporary name and is renamed onto health.json, so a reader never sees
// half a JSON document while the probe is running.
func writeHealthFile(dirFD int, r healthReport) error {
	b, err := json.Marshal(r)
	if err != nil {
		return err
	}
	fd, err := unix.Openat(dirFD, healthFileName+".tmp", unix.O_WRONLY|unix.O_CREAT|unix.O_TRUNC|unix.O_CLOEXEC, 0o644)
	if err != nil {
		return err
	}
	for len(b) > 0 {
		n, werr := unix.Write(fd, b)
		if werr != nil {
			unix.Close(fd)
			return werr
		}
		b = b[n:]
	}
	if err := unix.Close(fd); err != nil {
		return err
	}
	return unix.Renameat(dirFD, healthFileName+".tmp", dirFD, healthFileName)
}

// healthDecision is the state machine of one probe, kept as a plain function so
// it can be tested without a box: docker keeps "starting" while the box boots
// (or until the first success), turns "unhealthy" only after `retries` failures
// in a row, and a success resets the streak.
func healthDecision(prev string, exit, streak, retries int, inStartPeriod bool) (string, int) {
	if exit == 0 {
		return "healthy", 0
	}
	streak++
	if inStartPeriod {
		// A failing check during the start period says nothing about health.
		return "starting", streak
	}
	if streak >= retries {
		return "unhealthy", streak
	}
	if prev == "" {
		return "starting", streak
	}
	return prev, streak
}

// capWriter keeps at most max bytes and drops the rest, so a chatty probe
// cannot fill the box's state file.
type capWriter struct {
	mu  sync.Mutex
	buf []byte
}

func (w *capWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if room := maxProbeOutput - len(w.buf); room > 0 {
		if len(p) > room {
			w.buf = append(w.buf, p[:room]...)
		} else {
			w.buf = append(w.buf, p...)
		}
	}
	return len(p), nil
}

func (w *capWriter) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return strings.TrimSpace(string(w.buf))
}

// probeArgv turns the check's form into a command line: a CMD form is exec'd
// directly (an image without a shell needs that), everything else goes through
// /bin/sh -c exactly as docker runs it.
func probeArgv(test []string) []string {
	switch {
	case len(test) == 0:
		return nil
	case test[0] == "CMD-SHELL":
		return []string{"/bin/sh", "-c", strings.Join(test[1:], " ")}
	case test[0] == "CMD":
		return append([]string{}, test[1:]...)
	}
	return append([]string{}, test...)
}

// runProbe runs one check inside the box. It runs as the box's user and in its
// working directory, like the program itself and like docker's exec.
func runProbe(spec runSpec, argv []string, timeout time.Duration) (int, string) {
	if len(argv) == 0 {
		return 127, "healthcheck has no command"
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Env = spec.Env
	cmd.Dir = spec.Cwd
	out := &capWriter{}
	cmd.Stdout, cmd.Stderr = out, out
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	ids := userIDs{UID: spec.UID, GID: spec.GID, Groups: spec.Groups}
	if spec.Userns == "keep-id" && !ids.isRoot() {
		attr := keepIDAttr(ids)
		attr.Setpgid = true
		cmd.SysProcAttr = attr
	}
	if err := cmd.Start(); err != nil {
		return 127, err.Error()
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		return exitCode(err), out.String()
	case <-time.After(timeout):
		// The whole process group goes: a check that started children would
		// otherwise leave them behind and the next probe would run beside them.
		syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		<-done
		msg := out.String()
		if msg != "" {
			msg += " "
		}
		return 124, msg + "healthcheck timed out after " + timeout.String()
	}
}

// runHealthLoop is the periodic check: a goroutine of the box's init, so it
// lives exactly as long as the box and needs no daemon, no systemd timer and no
// separate checker process. The first probe runs shortly after the program
// starts, then the interval; during the start period the start interval
// governs, which is what Docker 25+ does for a database that boots slowly.
func runHealthLoop(dirFD int, started time.Time, spec runSpec) {
	if !spec.Health.enabled() {
		return
	}
	hc := spec.Health.withDefaults()
	argv := probeArgv(hc.Test)
	report := healthReport{Status: "starting"}
	_ = writeHealthFile(dirFD, report)
	first := true
	for {
		if first {
			// Let the program exec before the first probe: a check that runs
			// before the process exists answers about the wrong thing.
			time.Sleep(100 * time.Millisecond)
			first = false
		} else {
			wait := hc.Interval
			if hc.StartInterval > 0 && hc.StartPeriod > 0 && time.Since(started) < hc.StartPeriod {
				wait = hc.StartInterval
			}
			time.Sleep(wait)
		}
		probeStart := time.Now()
		exit, output := runProbe(spec, argv, hc.Timeout)
		probeEnd := time.Now()
		inStart := hc.StartPeriod > 0 && probeStart.Sub(started) < hc.StartPeriod
		report.Status, report.FailingStreak = healthDecision(report.Status, exit, report.FailingStreak, hc.Retries, inStart)
		report.Log = append(report.Log, healthProbe{Start: probeStart, End: probeEnd, Exit: exit, Output: output})
		if len(report.Log) > maxHealthLog {
			report.Log = report.Log[len(report.Log)-maxHealthLog:]
		}
		_ = writeHealthFile(dirFD, report)
	}
}
