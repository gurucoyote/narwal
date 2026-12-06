//go:build linux

package narwal

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// launchBox is the one place that starts a box's process and keeps its
// bookkeeping: run, start and restart all end here, so a restarted box cannot
// drift away from a freshly run one.
func launchBox(dir, name, image, netMode string, argv []string, detach, autoRM bool, id string, stdin, stdout, stderr *os.File) int {
	return launch(dir, name, image, netMode, argv, detach, autoRM, id, false, stdin, stdout, stderr)
}

func launch(dir, name, image, netMode string, argv []string, detach, autoRM bool, id string, quiet bool, stdin, stdout, stderr *os.File) int {
	logFile, err := os.OpenFile(filepath.Join(dir, "log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		fmt.Fprintf(stderr, "narwal run: %v\n", err)
		return 1
	}
	defer logFile.Close()

	// The re-exec has to name the entry point exactly as the running binary
	// expects it. os.Args[0] is useless here: the multicall dispatcher rewrites it
	// to the command name ("narwal") even though the file on disk is akmesh, and
	// a first attempt with os.Args[0] started the child with "__init", which the
	// dispatcher refused as an unknown command. /proc/self/exe is the file.
	exe := "/proc/self/exe"
	childArgs := []string{"__init", dir}
	if real, err := os.Readlink(exe); err != nil || filepath.Base(real) != "narwal" {
		childArgs = append([]string{"narwal"}, childArgs...)
	}
	// A box that runs in the foreground writes where the caller looks, and into
	// its log as well: "narwal logs NAME" works for a detached box and for one
	// that just ended, and a foreground run must not swallow the program's
	// output.
	var out, errOut io.Writer = logFile, logFile
	if !detach {
		out = io.MultiWriter(stdout, logFile)
		errOut = io.MultiWriter(stderr, logFile)
	}
	child := exec.Command(exe, childArgs...)
	// A detached box must not hold the caller's stdin: a harness that pipes its
	// own output would otherwise wait for the box to end (acmesh-vapx).
	if detach {
		if devNull, err := os.OpenFile("/dev/null", os.O_RDONLY, 0); err == nil {
			defer devNull.Close()
			child.Stdin = devNull
		} else {
			child.Stdin = stdin
		}
	} else {
		child.Stdin = stdin
	}
	child.Stdout = out
	child.Stderr = errOut
	cloneFlags := uintptr(unix.CLONE_NEWUSER | unix.CLONE_NEWPID | unix.CLONE_NEWUTS |
		unix.CLONE_NEWIPC | unix.CLONE_NEWNS)
	if netMode == "none" || netMode == "boxnet" || netMode == "pasta" {
		cloneFlags |= unix.CLONE_NEWNET
	}
	child.SysProcAttr = &syscall.SysProcAttr{
		Cloneflags:                 cloneFlags,
		UidMappings:                []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getuid(), Size: 1}},
		GidMappings:                []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getgid(), Size: 1}},
		GidMappingsEnableSetgroups: false,
	}
	// pasta's resolver has to exist before the box starts: the box mounts it
	// read-only over /etc/resolv.conf during setup, and the image stays clean.
	if netMode == "pasta" {
		if err := writePastaResolv(dir); err != nil {
			fmt.Fprintf(stderr, "narwal: %v\n", err)
			os.RemoveAll(dir)
			return 1
		}
	}
	if err := child.Start(); err != nil {
		fmt.Fprintf(stderr, "narwal: %v\n", err)
		os.RemoveAll(dir)
		return 1
	}

	// The box's network namespace exists now, so the host end of its veth can
	// be created with the peer placed directly inside it. The box's init waits
	// for net-ready before configuring eth0.
	if netMode == "boxnet" {
		if spec, ok := readSpecOf(dir); ok {
			c, err := loadNetConfig(spec.NetName)
			if err == nil {
				// The name is recorded before the pair is created, so a
				// half-finished attach can still be cleaned up by releaseBoxNet.
				os.WriteFile(filepath.Join(dir, "veth"), []byte(hostVethName(name)+"\n"), 0o644)
				err = attachVeth(name, spec.NetIP, child.Process.Pid, c)
			}
			if err != nil {
				fmt.Fprintf(stderr, "narwal: %v\n", err)
				child.Process.Kill()
				child.Wait()
				releaseBoxNet(dir, name)
				return 1
			}
			os.WriteFile(filepath.Join(dir, "net-ready"), []byte("1\n"), 0o644)
			if c, err := loadNetConfig(spec.NetName); err == nil {
				writeHosts(&c, boxesDir())
			}
			if len(spec.Ports) > 0 {
				if err := publishPorts(dir, spec.NetIP, spec.Ports, child.Process.Pid, stderr); err != nil {
					fmt.Fprintf(stderr, "narwal: %v\n", err)
					child.Process.Kill()
					child.Wait()
					releaseBoxNet(dir, name)
					return 1
				}
			}
		}
	}

	if netMode == "pasta" {
		if spec, ok := readSpecOf(dir); ok {
			if err := startPasta(dir, child.Process.Pid, spec.Ports, stderr); err != nil {
				fmt.Fprintf(stderr, "narwal: %v\n", err)
				child.Process.Kill()
				child.Wait()
				os.RemoveAll(dir)
				return 1
			}
		}
	}

	if id == "" {
		id = newID()
	}
	state := boxState{Name: name, ID: id, PID: child.Process.Pid, Image: image,
		ImageID: imageIDOf(image),
		Argv:    argv, Created: time.Now()}
	writeBoxState(dir, state)

	if detach {
		if !quiet {
			fmt.Fprintln(stdout, name)
		}
		go func() {
			child.Wait()
			releaseBoxNet(dir, name)
		}()
		return 0
	}
	err = child.Wait()
	code := exitCode(err)
	releaseBoxNet(dir, name)
	if autoRM {
		os.RemoveAll(dir)
	} else {
		state.ExitCode, state.Exited = code, true
		writeBoxState(dir, state)
	}
	return code
}

// releaseBoxNet gives the box's address back and removes its veth once the box
// is gone. Idempotent: a stop after the box ended finds nothing to undo.
func releaseBoxNet(dir, name string) {
	spec, ok := readSpecOf(dir)
	if !ok || spec.Net != "boxnet" {
		if ok && spec.Net == "pasta" {
			stopPasta(dir, os.Stderr)
		}
		return
	}
	detachVeth(dir)
	os.Remove(filepath.Join(dir, "net-ready"))
	netName := spec.NetName
	if netName == "" {
		netName = defaultNetName
	}
	if err := withNetLock(netName, func(c *netConfig) error {
		releaseAddress(c, name)
		return nil
	}); err != nil {
		return
	}
	if c, err := loadNetConfig(netName); err == nil {
		writeHosts(&c, boxesDir())
	}
}

// runStart is "narwal start" and, with restart set, "narwal restart".
//
// The honest semantics: a box is a process, and its writable layer is not kept
// after the program ends (it is unmounted with the box). So starting again does
// not resume old state - it starts the same image, argv, environment, mounts and
// host name in a fresh layer, under the same name and the same ID. restart
// stops first if the box still runs.
func runStart(args []string, stdout, stderr *os.File, restart bool) int {
	verb := "start"
	if restart {
		verb = "restart"
	}
	if len(args) != 1 {
		fmt.Fprintf(stderr, "narwal %s: usage: narwal %s NAME\n", verb, verb)
		return 2
	}
	name := args[0]
	dir := boxDir(name)
	st, err := readBoxState(dir)
	if err != nil {
		fmt.Fprintf(stderr, "narwal %s: no such box %q\n", verb, name)
		return 1
	}
	spec, ok := readSpecOf(dir)
	if !ok {
		fmt.Fprintf(stderr, "narwal %s: %s has no spec.json any more\n", verb, name)
		return 1
	}
	// A boxnet box was given its address back when it ended; starting again
	// reserves the same name's address afresh, so a stale IP never travels.
	if spec.Net == "boxnet" {
		netName := spec.NetName
		if netName == "" {
			netName = defaultNetName
		}
		c, err := loadNetConfig(netName)
		if err != nil {
			fmt.Fprintf(stderr, "narwal %s: %v\n", verb, err)
			return 1
		}
		if err := ensureBridge(c); err != nil {
			fmt.Fprintf(stderr, "narwal %s: network %s: %v (run \"narwal net-init\" once as root)\n", verb, netName, err)
			return 1
		}
		if err := withNetLock(netName, func(c *netConfig) error {
			var aerr error
			spec.NetIP, aerr = allocate(c, name)
			return aerr
		}); err != nil {
			fmt.Fprintf(stderr, "narwal %s: %v\n", verb, err)
			return 1
		}
		spec.NetName = netName
		if err := writeSpec(dir, spec); err != nil {
			fmt.Fprintf(stderr, "narwal %s: %v\n", verb, err)
			return 1
		}
		if c, err := loadNetConfig(netName); err == nil {
			writeHosts(&c, boxesDir())
		}
	}
	running := false
	if _, done := readExitCode(dir); !done {
		running = boxAlive(st.PID)
	}
	if running {
		if !restart {
			fmt.Fprintf(stderr, "narwal start: %s is already running\n", name)
			return 1
		}
		if code := runStop([]string{name}, stdout, stderr, false); code != 0 {
			return code
		}
		// runStop removed the exit file; give the process a moment to go.
		time.Sleep(100 * time.Millisecond)
	}
	os.Remove(filepath.Join(dir, "exit"))
	spec.BoxDir = dir
	if err := os.WriteFile(filepath.Join(dir, "log"), nil, 0o644); err != nil {
		fmt.Fprintf(stderr, "narwal %s: %v\n", verb, err)
		return 1
	}
	return launch(dir, name, st.Image, spec.Net, spec.Argv, true, false, st.ID, true, os.Stdin, stdout, stderr)
}
