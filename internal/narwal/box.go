//go:build linux

package narwal

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"
)

// boxAlive reports whether the process a box was started for still exists. A
// box has no other state than this: no pid means no box.
func boxAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	if err := syscall.Kill(pid, 0); err != nil && err != syscall.EPERM {
		return false
	}
	// A zombie still answers kill(0); /proc tells the difference.
	b, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat"))
	if err != nil {
		return false
	}
	fields := splitStat(string(b))
	return len(fields) > 0 && fields[0] != "Z"
}

// splitStat returns the state field first, then the command name, so that a
// process name with spaces in it cannot shift the columns.
func splitStat(s string) []string {
	var out []string
	i := 0
	for i < len(s) && s[i] != ')' {
		i++
	}
	if i+2 < len(s) {
		out = append(out, string(s[i+2]))
	}
	return out
}

// runPS prints one line per box.
func runPS(args []string, stdout, stderr *os.File) int {
	// A detached box's parent exits the moment it started the box, so nobody is
	// left to give the address back. Whoever looks next cleans up: ps is the
	// command a person runs after the box is gone.
	if os.Geteuid() == 0 {
		reconcileAllNets()
	}
	all, jsonOut := false, false
	var filter psFilter
	for i := 0; i < len(args); i++ {
		if v, ok := flagValue(args, &i, "--filter", "-f"); ok {
			if err := filter.add(v); err != nil {
				fmt.Fprintln(stderr, "narwal ps: "+err.Error())
				return 2
			}
			continue
		}
		switch a := args[i]; {
		case a == "-a" || a == "--all":
			all = true
		case a == "--format" && i+1 < len(args):
			i++
			jsonOut = args[i] == "json"
		case strings.HasPrefix(a, "--format="):
			jsonOut = strings.TrimPrefix(a, "--format=") == "json"
		case len(a) > 1 && strings.HasPrefix(a, "-"):
			fmt.Fprintf(stderr, "narwal ps: unknown flag %q (narwal ps --help)\n", a)
			return 2
		}
	}
	entries, err := psEntries(all, time.Now())
	if err != nil {
		fmt.Fprintf(stderr, "narwal ps: %v\n", err)
		return 1
	}
	if !filter.empty() {
		var kept []psEntry
		for _, e := range entries {
			if filter.match(e) {
				kept = append(kept, e)
			}
		}
		entries = kept
	}
	if jsonOut {
		for _, e := range entries {
			printJSONLine(stdout, e)
		}
		return 0
	}
	w := tabwriter.NewWriter(stdout, 0, 0, 3, ' ', 0)
	fmt.Fprintln(w, "CONTAINER ID\tIMAGE\tCOMMAND\tCREATED\tSTATUS\tPORTS\tNAMES")
	for _, e := range entries {
		cmd := e.Command
		if len(cmd) > 20 {
			cmd = cmd[:19] + "\u2026"
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
			shortOf(e.ID), e.Image, cmd, e.RunningFor, e.Status, e.Ports, e.Names)
	}
	return intErr(w.Flush())
}

// psFilter is what "--filter" collects. Docker's ps filter is "key=value"; a
// bare word keeps meaning what it did before (a label key), and every key this
// command does not know is refused instead of being read as a label - that was
// the silent wrong answer of 09.12.2026: "--filter health=unhealthy" looked for
// a label of that name and answered an empty list with rc=0.
type psFilter struct {
	labels []string
	health []string
	status []string
}

// The values docker's ps accepts for status. narwal only ever produces created,
// running and exited; the others are legal to ask for and simply match nothing.
var psStatusValues = map[string]bool{
	"created": true, "running": true, "paused": true,
	"restarting": true, "exited": true, "dead": true,
}

// psHealthValues comes from the healthcheck itself; "none" is a box without one.
var psHealthValues = map[string]bool{
	"healthy": true, "unhealthy": true, "starting": true, "none": true,
}

func (f *psFilter) add(v string) error {
	if v == "" {
		return fmt.Errorf("--filter takes KEY=VALUE (label=, health=, status=)")
	}
	key, val, hasValue := strings.Cut(v, "=")
	if !hasValue {
		f.labels = append(f.labels, key)
		return nil
	}
	switch key {
	case "label":
		if val == "" {
			return fmt.Errorf("--filter label= takes a KEY or KEY=VALUE")
		}
		f.labels = append(f.labels, val)
	case "health":
		if !psHealthValues[val] {
			return fmt.Errorf("--filter health= wants healthy, unhealthy, starting or none, not %q", val)
		}
		f.health = append(f.health, val)
	case "status":
		if !psStatusValues[val] {
			return fmt.Errorf("--filter status= wants created, running, paused, restarting, exited or dead, not %q", val)
		}
		f.status = append(f.status, val)
	default:
		return fmt.Errorf("--filter %q is not supported; narwal ps knows label=, health= and status=", key)
	}
	return nil
}

func (f psFilter) empty() bool {
	return len(f.labels) == 0 && len(f.health) == 0 && len(f.status) == 0
}

// match ANDs the keys and ORs the values of one key, as docker does.
func (f psFilter) match(e psEntry) bool {
	if len(f.labels) > 0 && !labelsMatch(e.Labels, f.labels) {
		return false
	}
	if len(f.status) > 0 && !contains(f.status, e.State) {
		return false
	}
	if len(f.health) > 0 {
		health := "none"
		if e.Health != nil {
			health = e.Health.Status
		}
		if !contains(f.health, health) {
			return false
		}
	}
	return true
}

func contains(want []string, have string) bool {
	for _, w := range want {
		if w == have {
			return true
		}
	}
	return false
}

// labelsMatch answers docker's label filter: "k" asks for the key, "k=v" for
// both parts.
func labelsMatch(labels string, want []string) bool {
	have := map[string]bool{}
	for _, kv := range strings.Split(labels, ",") {
		if kv != "" {
			have[kv] = true
		}
	}
	for _, w := range want {
		if have[w] {
			continue
		}
		if !strings.Contains(w, "=") {
			found := false
			for kv := range have {
				if strings.HasPrefix(kv, w+"=") {
					found = true
					break
				}
			}
			if found {
				continue
			}
		}
		return false
	}
	return true
}

// shortOf trims an ID the way Docker prints it in a table (12 digits).
func shortOf(id string) string {
	if len(id) > 12 {
		return id[:12]
	}
	return id
}

func runImages(args []string, stdout, stderr *os.File) int {
	jsonOut := false
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "--format" && i+1 < len(args):
			i++
			jsonOut = args[i] == "json"
		case strings.HasPrefix(a, "--format="):
			jsonOut = strings.TrimPrefix(a, "--format=") == "json"
		case len(a) > 1 && strings.HasPrefix(a, "-"):
			fmt.Fprintf(stderr, "narwal images: unknown flag %q (narwal images --help)\n", a)
			return 2
		}
	}
	entries, err := imageEntries()
	if err != nil {
		fmt.Fprintf(stderr, "narwal images: %v\n", err)
		return 1
	}
	if jsonOut {
		for _, e := range entries {
			printJSONLine(stdout, e)
		}
		return 0
	}
	w := tabwriter.NewWriter(stdout, 0, 0, 3, ' ', 0)
	fmt.Fprintln(w, "REPOSITORY\tTAG\tIMAGE ID\tCREATED\tSIZE")
	for _, e := range entries {
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", e.Repository, e.Tag, e.ID, e.Created, e.Size)
	}
	return intErr(w.Flush())
}

func intErr(err error) int {
	if err != nil {
		return 1
	}
	return 0
}

// runLogs prints what the box wrote.
func runLogs(args []string, stdout, stderr *os.File) int {
	if !onlyWords("logs", args, stderr) {
		return 2
	}
	if len(args) == 0 {
		fmt.Fprintln(stderr, "narwal logs: name a box")
		return 2
	}
	f, err := os.Open(filepath.Join(boxDir(args[0]), "log"))
	if err != nil {
		fmt.Fprintf(stderr, "narwal logs: %v\n", err)
		return 1
	}
	defer f.Close()
	buf := make([]byte, 32*1024)
	for {
		n, err := f.Read(buf)
		if n > 0 {
			stdout.Write(buf[:n])
		}
		if err != nil {
			break
		}
	}
	return 0
}

// boxIsProcess reports whether pid is still the process this box directory
// started. A pid alone proves nothing: the kernel hands numbers out again, and
// signalling a recycled pid hits a stranger. The box's init carries its own
// directory in argv, so the command line is the identity check.
func boxIsProcess(pid int, dir string) bool {
	if pid <= 0 {
		return false
	}
	b, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "cmdline"))
	if err != nil {
		return false
	}
	for _, arg := range strings.Split(string(b), "\x00") {
		if arg == dir {
			return true
		}
	}
	return false
}

// runStop ends a box: SIGTERM to the box's PID 1, a moment to go away, then
// SIGKILL. With remove it also forgets the directory.
// runStop takes docker's flags: -f/--force and -v/--volumes change nothing
// here (a box never asks, and its writable layer always goes with it), but a
// script that passes them must not be told the flag is a box name.
func runStop(args []string, stdout, stderr *os.File, remove bool) int {
	verb := "stop"
	if remove {
		verb = "rm"
	}
	var names []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "-f" || a == "--force" || a == "-v" || a == "--volumes":
			continue
		case a == "--":
			names = append(names, args[i+1:]...)
			i = len(args)
		case strings.HasPrefix(a, "-") && len(a) > 1:
			fmt.Fprintf(stderr, "narwal %s: unknown flag %q\n", verb, a)
			return 2
		default:
			names = append(names, a)
		}
	}
	if len(names) == 0 {
		fmt.Fprintf(stderr, "narwal %s: name a box\n", verb)
		return 2
	}
	code := 0
	for _, name := range names {
		if c := stopOne(name, stdout, stderr, remove); c != 0 {
			code = c
		}
	}
	return code
}

// stopOne is one box, end to end: signal it if it still runs, give its network
// place back, and remove the directory when that is what was asked.
// boxPhase says where a box stands, from the files it left: created (made by
// the API's create and never started), running, or exited.
func boxPhase(dir string, st boxState) string {
	if _, done := readExitCode(dir); done {
		return "exited"
	}
	if boxAlive(st.PID) {
		return "running"
	}
	if _, err := os.Stat(filepath.Join(dir, "created")); err == nil {
		return "created"
	}
	return "exited"
}

// stopBox ends a box without printing anything: SIGTERM to its PID 1, then
// SIGKILL after the timeout, and its network place goes back. The CLI and the
// API both end here, so a stopped box cannot drift between the two.
func stopBox(dir, name string, timeout time.Duration) error {
	st, err := readBoxState(dir)
	if err != nil {
		return err
	}
	_, finished := readExitCode(dir)
	if !finished && boxAlive(st.PID) && boxIsProcess(st.PID, dir) {
		syscall.Kill(st.PID, syscall.SIGTERM)
		deadline := time.Now().Add(timeout)
		for time.Now().Before(deadline) {
			if !boxAlive(st.PID) {
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
		if boxAlive(st.PID) {
			syscall.Kill(st.PID, syscall.SIGKILL)
			time.Sleep(100 * time.Millisecond)
		}
	}
	releaseBoxNet(dir, name)
	return nil
}

func stopOne(name string, stdout, stderr *os.File, remove bool) int {
	dir := boxDir(name)
	if _, err := readBoxState(dir); err != nil {
		// A leftover directory has no state and no box; rm is exactly the
		// command meant to take it away, so it must not refuse.
		if remove {
			if _, statErr := os.Stat(dir); statErr == nil {
				if err := os.RemoveAll(dir); err != nil {
					fmt.Fprintf(stderr, "narwal rm: %v\n", err)
					return 1
				}
				fmt.Fprintf(stdout, "Removed %s (it had no state left)\n", name)
				return 0
			}
		}
		fmt.Fprintf(stderr, "narwal: no box named %q\n", name)
		return 1
	}
	// A box that already wrote its exit code is done; its pid may belong to
	// something else by now, so nothing gets signalled (stopBox checks that).
	if err := stopBox(dir, name, 5*time.Second); err != nil {
		fmt.Fprintf(stderr, "narwal: %v\n", err)
		return 1
	}
	// A box that is stopped is killed, and a killed init never reaches its own
	// cleanup: the console socket stays in the box directory (kern measured the
	// same and gave the job to a helper that outlives the supervisor; here the
	// host is still there, so it takes it). Without this a restart finds a stale
	// socket, and attach to a stopped box finds one that answers nobody.
	_ = os.Remove(filepath.Join(dir, consoleSock))
	if remove {
		if err := os.RemoveAll(dir); err != nil {
			fmt.Fprintf(stderr, "narwal rm: %v\n", err)
			return 1
		}
		return 0
	}
	fmt.Fprintln(stdout, name)
	return 0
}

// runImages lists what is unpacked.
