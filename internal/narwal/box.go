//go:build linux

package narwal

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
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
	entries, err := os.ReadDir(boxesDir())
	if err != nil {
		if os.IsNotExist(err) {
			return 0
		}
		fmt.Fprintf(stderr, "narwal ps: %v\n", err)
		return 1
	}
	w := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "NAME\tPID\tIMAGE\tSTATUS\tAGE")
	now := time.Now()
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		dir := filepath.Join(boxesDir(), e.Name())
		st, err := readBoxState(dir)
		if err != nil {
			continue
		}
		if st.Name == "" {
			st.Name = e.Name()
		}
		status := "running"
		if code, done := readExitCode(dir); done {
			status = fmt.Sprintf("exited(%d)", code)
			st.PID = 0
		} else if !boxAlive(st.PID) {
			status = "exited"
		}
		age := "-"
		if !st.Created.IsZero() {
			age = now.Sub(st.Created).Truncate(time.Second).String()
		}
		fmt.Fprintf(w, "%s\t%d\t%s\t%s\t%s\n", st.Name, st.PID, st.Image, status, age)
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

// runStop ends a box: SIGTERM to the box's PID 1, a moment to go away, then
// SIGKILL. With remove it also forgets the directory.
func runStop(args []string, stdout, stderr *os.File, remove bool) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "narwal stop: name a box")
		return 2
	}
	name := args[0]
	dir := boxDir(name)
	st, err := readBoxState(dir)
	if err != nil {
		fmt.Fprintf(stderr, "narwal: no box named %q\n", name)
		return 1
	}
	if boxAlive(st.PID) {
		syscall.Kill(st.PID, syscall.SIGTERM)
		deadline := time.Now().Add(5 * time.Second)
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
func runImages(args []string, stdout, stderr *os.File) int {
	entries, err := os.ReadDir(imagesDir())
	if err != nil {
		if os.IsNotExist(err) {
			return 0
		}
		fmt.Fprintf(stderr, "narwal images: %v\n", err)
		return 1
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		fmt.Fprintln(stdout, e.Name())
	}
	return 0
}
