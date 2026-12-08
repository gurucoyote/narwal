//go:build linux

package narwal

import (
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"time"
)

// The published port runs as its own process, once per port, and ends when the
// box ends. It is not a daemon: it is started by "narwal run -p", it dies with
// the box, and nothing restarts it.
//
// Why a child and not a goroutine: a detached run returns at once, so a
// goroutine in that process would die with the CLI while the box keeps running.

// forwardArgs is the command line of a forwarder.
type forwardArgs struct {
	Listen string
	Target string
	PID    int
}

// runForward is the "__forward" entry point.
func runForward(args []string, stderr *os.File) int {
	var f forwardArgs
	for i := 0; i < len(args); i++ {
		if v, ok := flagValue(args, &i, "--listen", ""); ok {
			f.Listen = v
			continue
		}
		if v, ok := flagValue(args, &i, "--target", ""); ok {
			f.Target = v
			continue
		}
		if v, ok := flagValue(args, &i, "--pid", ""); ok {
			f.PID, _ = strconv.Atoi(v)
			continue
		}
		fmt.Fprintf(stderr, "narwal __forward: unknown argument %q\n", args[i])
		return 2
	}
	if f.Listen == "" || f.Target == "" || f.PID <= 0 {
		fmt.Fprintln(stderr, "narwal __forward: --listen, --target and --pid are required")
		return 2
	}
	return forwardLoop(f, stderr)
}

// forwardLoop copies bytes both ways, one goroutine per connection, until the
// box's process is gone.
func forwardLoop(f forwardArgs, stderr *os.File) int {
	ln, err := net.Listen("tcp", f.Listen)
	if err != nil {
		fmt.Fprintf(stderr, "narwal: publish %s: %v\n", f.Listen, err)
		return 1
	}
	defer ln.Close()

	done := make(chan struct{})
	go func() {
		for {
			if !boxAlive(f.PID) {
				close(done)
				ln.Close()
				return
			}
			time.Sleep(500 * time.Millisecond)
		}
	}()

	for {
		conn, err := ln.Accept()
		if err != nil {
			select {
			case <-done:
				return 0
			default:
			}
			return 0
		}
		go func(c net.Conn) {
			defer c.Close()
			up, err := net.DialTimeout("tcp", f.Target, 5*time.Second)
			if err != nil {
				return
			}
			defer up.Close()
			// Half-close, never Close: a client that is done sending (curl with
			// a short body, busybox nc with piped stdin) would otherwise have the
			// target connection closed before the answer arrives. Measured
			// 04.12.2026: through the forwarder nothing came back, directly it did.
			go func() {
				io.Copy(up, c)
				if t, ok := up.(*net.TCPConn); ok {
					t.CloseWrite()
					return
				}
				up.Close()
			}()
			io.Copy(c, up)
		}(conn)
	}
}

// hasRandomPort says whether any published port leaves the host port to the
// daemon ("0:BOX"), which is what docker does with an empty HostPort.
func hasRandomPort(ports []string) bool {
	for _, p := range ports {
		if _, host, _, _, err := splitPort(p); err == nil && host == "0" {
			return true
		}
	}
	return false
}

// resolveRandomPorts fills in a free host port for every "0:BOX" entry. The
// probe is the same one publishPorts uses: listen on the wildcard, keep the
// number, close it, and the forwarder takes it a moment later.
func resolveRandomPorts(ports []string) ([]string, error) {
	out := make([]string, len(ports))
	used := map[string]bool{}
	for i, p := range ports {
		_, hostPort, boxPort, proto, err := splitPort(p)
		if err != nil {
			return nil, err
		}
		if hostPort != "0" {
			out[i] = p
			used[hostPort] = true
			continue
		}
		var chosen string
		for attempt := 0; attempt < 20; attempt++ {
			l, err := net.Listen("tcp", "0.0.0.0:0")
			if err != nil {
				return nil, fmt.Errorf("port for %s: %v", boxPort, err)
			}
			chosen = strconv.Itoa(l.Addr().(*net.TCPAddr).Port)
			l.Close()
			if !used[chosen] {
				break
			}
			chosen = ""
		}
		if chosen == "" {
			return nil, fmt.Errorf("no free host port for %s/tcp", boxPort)
		}
		used[chosen] = true
		out[i] = chosen + ":" + boxPort
		if proto != "tcp" {
			return nil, fmt.Errorf("port %s: only tcp is supported", proto)
		}
	}
	return out, nil
}

// publishPorts starts one forwarder per -p argument. The listen port is probed
// in the caller so a busy port is an error in the run, not a silent child death.
func publishPorts(dir, boxIP string, ports []string, pid int, stderr *os.File) error {
	for _, spec := range ports {
		_, hostPort, boxPort, _, err := splitPort(spec)
		if err != nil {
			return err
		}
		listen := "0.0.0.0:" + hostPort
		// Probe with patience: the forwarder of the previous box checks only
		// every 500 ms whether its box is gone, so at a restart the port is
		// still held for a moment. Failing at once would turn every
		// force-recreate of a published port into an error (measured
		// 05.12.2026: "bind: address already in use" on the new start).
		var probe net.Listener
		var probeErr error
		for attempt := 0; attempt < 12; attempt++ {
			probe, probeErr = net.Listen("tcp", listen)
			if probeErr == nil {
				break
			}
			time.Sleep(200 * time.Millisecond)
		}
		if probeErr != nil {
			return fmt.Errorf("-p %s: %v", spec, probeErr)
		}
		probe.Close()

		argv := selfArgs("__forward", "--listen", listen,
			"--target", net.JoinHostPort(boxIP, boxPort), "--pid", strconv.Itoa(pid))
		c := exec.Command("/proc/self/exe", argv...)
		c.Env = initEnv()
		// The forwarder outlives this call in detach mode. Handing it our own
		// stderr would keep the caller's pipe open and make "narwal run -d | ..."
		// hang until the box ends (measured 04.12.2026), so it writes its own log.
		fwdLog, err := os.OpenFile(filepath.Join(dir, "forward-"+hostPort+".log"),
			os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
		if err == nil {
			defer fwdLog.Close()
			c.Stderr = fwdLog
		} else {
			c.Stderr = stderr
		}
		if err := c.Start(); err != nil {
			return fmt.Errorf("-p %s: %v", spec, err)
		}
		go c.Wait()
		os.WriteFile(filepath.Join(dir, "forward-"+hostPort), []byte(strconv.Itoa(c.Process.Pid)), 0o644)
		// The child needs a moment to bind. A tool that checks the published
		// port as soon as "start" returns - testcontainers' reaper does exactly
		// that, with one retry - would otherwise see a refused port and declare
		// the box broken (measured 08.12.2026: "external check: check target:
		// retries: 1"). Started means the port answers.
		deadline := time.Now().Add(3 * time.Second)
		for {
			conn, derr := net.DialTimeout("tcp", "127.0.0.1:"+hostPort, 200*time.Millisecond)
			if derr == nil {
				conn.Close()
				break
			}
			if time.Now().After(deadline) {
				return fmt.Errorf("-p %s: the forwarder did not come up: %v", spec, derr)
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
	return nil
}

// waitForwarders is not a kill: the forwarders end themselves when the box's
// pid is gone. They are started per port and die with the box, so nothing here
// has to stop them.
