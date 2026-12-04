//go:build linux

package narwal

import (
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/vishvananda/netlink"
)

// pastaBinary is a variable so a test can point at a stub.
var pastaBinary = "pasta"

// pastaMinimum is the oldest version whose flags narwal uses: --netns,
// --config-net and -t/-u. The options moved between releases, and a pasta that
// does not know them would half-work, so the version is checked before a box
// starts (acmesh-vapx).
const pastaMinimum = "2024_01_01"

// pastaPath finds pasta, or says which package installs it. A silent fallback to
// none or host would leave the caller with a box that has no network while the
// command line promised one.
func pastaPath() (string, error) {
	path, err := exec.LookPath(pastaBinary)
	if err != nil {
		return "", fmt.Errorf("--net pasta needs pasta, and it is not in PATH (Alpine package: passt)")
	}
	out, err := exec.Command(path, "--version").Output()
	if err != nil {
		return "", fmt.Errorf("%s --version failed: %v", pastaBinary, err)
	}
	version := firstVersion(string(out))
	if version == "" {
		return "", fmt.Errorf("%s did not name a version: %q", pastaBinary, strings.TrimSpace(string(out)))
	}
	if version < pastaMinimum {
		return "", fmt.Errorf("pasta %s is too old; -t/--netns/--config-net need at least %s", version, pastaMinimum)
	}
	return path, nil
}

// firstVersion pulls the date-shaped version out of "pasta 2025_06_11.0293c6f".
func firstVersion(text string) string {
	for _, field := range strings.Fields(text) {
		if len(field) >= 10 && strings.Count(field[:10], "_") == 2 {
			return field[:10]
		}
	}
	return ""
}

// pastaArgs builds the command that gives the box its outgoing path. The box keeps
// its own network namespace (as with --net none); pasta joins it and runs the
// stack in the user's own process, so no host rule and no root is needed.
func pastaArgs(path string, pid int, ports []string) ([]string, error) {
	// No --config-net: that copies the host's addresses and interface names into
	// the box, so the box would answer with the host's own IP (measured
	// 04.12.2026: eth2 192.168.178.59/24). The box configures its own side
	// instead (configurePastaNet), the same way it does for --net boxnet.
	args := []string{
		"--netns", fmt.Sprintf("/proc/%d/ns/net", pid),
		// No --config-net: it copies the host's address and interface name into
		// the box (measured twice: eth2 192.168.178.59/24), and --no-copy-addrs is
		// deprecated and ignored. The box configures its own side instead
		// (configurePastaNet); -p stays refused for pasta until pasta delivers an
		// inbound connection into the box (measured with pasta 2025_06_11 and
		// 2026_10_02, both silent).
		"--dns-forward", pastaDNS,
	}
	// Started as root, pasta drops to nobody and then cannot open the box's
	// namespace ("Permission denied", measured 04.12.2026). Root here already
	// is the caller's own uid mapping, so it stays root.
	if os.Geteuid() == 0 {
		args = append(args, "--runas", "0:0")
	}
	// AKMESH_PASTA_DEBUG=1 puts pasta's own log into the box's pasta.log; without
	// it a silent forwarding problem has nothing to read.
	if os.Getenv("AKMESH_PASTA_DEBUG") == "1" {
		args = append(args, "--debug")
	}
	// ports stays empty for now; -p is refused in run.go until pasta delivers a
	// connection into the box (acmesh-vapx).
	for _, spec := range ports {
		_, hostPort, boxPort, proto, err := splitPort(spec)
		if err != nil {
			return nil, err
		}
		flagName := "-t"
		if proto == "udp" {
			flagName = "-u"
		}
		args = append(args, flagName, hostPort+":"+boxPort)
	}
	return args, nil
}

// pastaDNS is the address pasta listens on for DNS inside the box; it forwards to
// the host's own resolvers.
const pastaDNS = "10.0.2.3"

// startPasta runs pasta as a child of narwal, in the box's namespace, and records
// its pid so stop and rm can take it down with the box.
func startPasta(dir string, pid int, ports []string, stderr *os.File) error {
	path, err := pastaPath()
	if err != nil {
		return err
	}
	args, err := pastaArgs(path, pid, ports)
	if err != nil {
		return err
	}
	log, err := os.OpenFile(filepath.Join(dir, "pasta.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	defer log.Close()
	// The command line is written first: when pasta does not do what the flags
	// promise, the log says what it was asked to do.
	fmt.Fprintf(log, "pasta %s\n", strings.Join(args, " "))
	cmd := exec.Command(path, args...)
	cmd.Stdout, cmd.Stderr = log, log
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("pasta: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "pasta.pid"), []byte(strconv.Itoa(cmd.Process.Pid)+"\n"), 0o644); err != nil {
		cmd.Process.Kill()
		return err
	}
	// Nobody waits for a box's pasta; reaping it here keeps it from lingering as
	// a zombie of this process.
	go cmd.Wait()
	return nil
}

// stopPasta ends the box's pasta. Called from releaseBoxNet, so a stop, a rm and a
// box that ends by itself all clean up the same way.
func stopPasta(dir string, stderr *os.File) {
	data, err := os.ReadFile(filepath.Join(dir, "pasta.pid"))
	if err != nil {
		return
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		return
	}
	if proc, err := os.FindProcess(pid); err == nil {
		proc.Signal(os.Interrupt)
	}
	os.Remove(filepath.Join(dir, "pasta.pid"))
}

// writePastaResolv teaches the box to ask pasta for DNS. The image's own
// resolv.conf points at WSL's gateway, which does not exist here.
func writePastaResolv(rootfs string) error {
	path := filepath.Join(rootfs, "etc", "resolv.conf")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, []byte("nameserver "+pastaDNS+"\n"), 0o644)
}

// pastaWanted reports the flag in one place, so run and start agree.
func pastaWanted(netMode string) bool { return netMode == "pasta" }

// pastaBoxAddr is the address the box gives itself; pastaDNS is the resolver and
// pasta's gateway sits on .2, as with slirp4netns and passt's own convention.
const (
	pastaBoxAddr = "10.0.2.15"
	pastaBoxMask = 24
	pastaGateway = "10.0.2.2"
)

// configurePastaNet runs inside the box, as PID 1 of its namespaces: wait for the
// interface pasta created, give it the address and a default route. Without this
// the namespace has only lo (measured 04.12.2026).
func configurePastaNet(timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	var dev netlink.Link
	for {
		links, err := netlink.LinkList()
		if err != nil {
			return err
		}
		for _, l := range links {
			if l.Attrs().Name != "lo" && l.Attrs().Name != boxIface {
				dev = l
				break
			}
			if l.Attrs().Name == boxIface {
				dev = l
				break
			}
		}
		if dev != nil || time.Now().After(deadline) {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if dev == nil {
		return fmt.Errorf("network: pasta did not create an interface within %s", timeout)
	}
	h, err := netlink.NewHandle()
	if err != nil {
		return err
	}
	defer h.Close()
	ip := net.ParseIP(pastaBoxAddr)
	addr := &netlink.Addr{IPNet: &net.IPNet{IP: ip, Mask: net.CIDRMask(pastaBoxMask, 32)}}
	if err := h.AddrAdd(dev, addr); err != nil && !strings.Contains(fmt.Sprint(err), "file exists") {
		return fmt.Errorf("network: address %s: %w", pastaBoxAddr, err)
	}
	if err := h.LinkSetUp(dev); err != nil {
		return fmt.Errorf("network: up %s: %w", dev.Attrs().Name, err)
	}
	gw := net.ParseIP(pastaGateway)
	if err := h.RouteAdd(&netlink.Route{LinkIndex: dev.Attrs().Index, Gw: gw}); err != nil &&
		!strings.Contains(fmt.Sprint(err), "file exists") {
		return fmt.Errorf("network: default route: %w", err)
	}
	return nil
}
