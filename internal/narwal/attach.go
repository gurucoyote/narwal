//go:build linux

package narwal

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
)

// runAttach is "narwal attach NAME": the caller's terminal becomes the terminal
// of a box that was started detached with -t.
//
// What it cannot do, it says. A box started without -t has no terminal to attach
// to - its output already is the log, and docker's "attach" would stream exactly
// that. A box started in the foreground with -t has a terminal, but the narwal
// that started it holds it; a second reader would be a lie.
func runAttach(args []string, stdin, stdout, stderr *os.File) int {
	if !onlyWords("attach", args, stderr) {
		return 2
	}
	if len(args) == 0 {
		fmt.Fprintln(stderr, "narwal attach: name a box")
		return 2
	}
	name := args[0]
	dir := boxDir(name)
	spec, ok := readSpecOf(dir)
	if !ok {
		fmt.Fprintf(stderr, "narwal attach: no box named %s\n", name)
		return 1
	}
	st, err := readBoxState(dir)
	if err != nil || boxPhase(dir, st) != "running" {
		fmt.Fprintf(stderr, "narwal attach: box %s is not running: start it first (narwal start %s)\n", name, name)
		return 1
	}
	if !spec.Tty && !spec.Stdin {
		// Docker would stream the container's stdout here; in narwal that stream
		// already is the log, and there is nothing to type into.
		fmt.Fprintf(stderr, "narwal attach: box %s takes nothing: it was started without -t and without -i. Its output is in narwal logs %s. Start it with -d -t for a terminal, or -d -i to type into its stdin\n", name, name)
		return 1
	}
	conn, err := net.Dial("unix", filepath.Join(dir, consoleSock))
	if err != nil {
		// The box runs and asked for a terminal (or open stdin), so the socket is
		// missing for one reason: it was started in the foreground, where this
		// process's own terminal is the one that belongs to the box.
		if spec.Tty {
			fmt.Fprintf(stderr, "narwal attach: box %s has a terminal, but the narwal that started it holds it. Start the box detached (narwal run -d -t) and attach to that\n", name)
		} else {
			fmt.Fprintf(stderr, "narwal attach: box %s keeps its stdin open, but the narwal that started it holds it. Start the box detached (narwal run -d -i) and attach to that\n", name)
		}
		return 1
	}
	defer conn.Close()
	return attachClient(conn, dir, spec.Tty, stdin, stdout, stderr)
}
