//go:build linux

package narwal

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// The box network: one bridge per named network, one address per box, names
// resolved through each box's /etc/hosts. No DNS server, no config daemon.
//
// Everything lives under <store>/net/ so that removing the store removes it:
//
//	<root>/net/<name>.json   the network's config and its allocations
//	<root>/net/<name>.lock   the lock that keeps two starts from taking one IP
//
// A box's /etc/hosts is written into its own directory and bind-mounted by the
// box's init, so that adding a box updates the others by rewriting a file.
const (
	defaultNetName    = "narwal0"
	defaultNetSubnet  = "10.42.0.0/16"
	defaultNetGateway = "10.42.0.1"
	boxIface          = "eth0"
	hostsFileName     = "hosts"
)

type netConfig struct {
	Name    string            `json:"name"`
	Bridge  string            `json:"bridge"`
	Subnet  string            `json:"subnet"`
	Gateway string            `json:"gateway"`
	Egress  bool              `json:"egress"`
	Boxes   map[string]string `json:"boxes"`
	// Aliases maps a box name to the extra names it also answers to. Compose
	// writes one entry per service so that "web" reaches the box that runs it,
	// the same way docker puts the container's network aliases into its DNS.
	Aliases map[string][]string `json:"aliases,omitempty"`
}

func netRoot() string               { return filepath.Join(storeRoot(), "net") }
func netConfigPath(n string) string { return filepath.Join(netRoot(), n+".json") }
func netLockPath(n string) string   { return filepath.Join(netRoot(), n+".lock") }

// bridgeName is the host interface for a narwal network. IFNAMSIZ is 15, a
// name longer than that is silently truncated by the kernel, which would make
// two networks share one bridge - so it is cut here and checked by the caller.
func bridgeName(netName string) string {
	b := "nw" + strings.Map(func(r rune) rune {
		if r == '/' || r == ' ' || r == ':' {
			return '-'
		}
		return r
	}, netName)
	if len(b) > 15 {
		b = b[:15]
	}
	return b
}

func defaultNetConfig(name string) netConfig {
	return netConfig{
		Name: name, Bridge: bridgeName(name),
		Subnet: defaultNetSubnet, Gateway: defaultNetGateway,
		Boxes: map[string]string{}, Aliases: map[string][]string{},
	}
}

// parseNet checks the subnet and the gateway against each other once, so that a
// wrong pair fails at creation and not at the first box start.
func (c *netConfig) parseNet() (*net.IPNet, net.IP, error) {
	_, subnet, err := net.ParseCIDR(c.Subnet)
	if err != nil {
		return nil, nil, fmt.Errorf("network %q: subnet %q: %v", c.Name, c.Subnet, err)
	}
	gw := net.ParseIP(c.Gateway)
	if gw == nil {
		return nil, nil, fmt.Errorf("network %q: gateway %q is not an IP", c.Name, c.Gateway)
	}
	if !subnet.Contains(gw) {
		return nil, nil, fmt.Errorf("network %q: gateway %s is outside %s", c.Name, c.Gateway, c.Subnet)
	}
	if ones, bits := subnet.Mask.Size(); bits-ones < 2 {
		return nil, nil, fmt.Errorf("network %q: subnet %s is too small for boxes", c.Name, c.Subnet)
	}
	return subnet, gw, nil
}

func loadNetConfig(name string) (netConfig, error) {
	var c netConfig
	b, err := os.ReadFile(netConfigPath(name))
	if err != nil {
		if os.IsNotExist(err) {
			return defaultNetConfig(name), nil
		}
		return c, err
	}
	if err := json.Unmarshal(b, &c); err != nil {
		return c, fmt.Errorf("network %q: %v", name, err)
	}
	if c.Boxes == nil {
		c.Boxes = map[string]string{}
	}
	if c.Name == "" {
		c.Name = name
	}
	if c.Bridge == "" {
		c.Bridge = bridgeName(name)
	}
	if c.Subnet == "" {
		c.Subnet = defaultNetSubnet
	}
	if c.Gateway == "" {
		c.Gateway = defaultNetGateway
	}
	return c, nil
}

func saveNetConfig(c netConfig) error {
	if err := os.MkdirAll(netRoot(), 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	tmp := netConfigPath(c.Name) + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, netConfigPath(c.Name))
}

// withNetLock runs fn with the network's config loaded and saves it afterwards.
// Two parallel starts must not draw the same address, so the whole read-change-
// write cycle sits under one flock.
func withNetLock(name string, fn func(*netConfig) error) error {
	if err := os.MkdirAll(netRoot(), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(netLockPath(name), os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	defer syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	c, err := loadNetConfig(name)
	if err != nil {
		return err
	}
	if err := fn(&c); err != nil {
		return err
	}
	return saveNetConfig(c)
}

// allocate gives the box the lowest free host address in the subnet and returns
// it. .1 is the gateway and .0/.255 are not host addresses.
func allocate(c *netConfig, box string) (string, error) {
	subnet, gw, err := c.parseNet()
	if err != nil {
		return "", err
	}
	if ip, ok := c.Boxes[box]; ok {
		return ip, nil
	}
	used := map[string]bool{gw.String(): true}
	for _, ip := range c.Boxes {
		used[ip] = true
	}
	base := subnet.IP.To4()
	if base == nil {
		return "", fmt.Errorf("network %q: only IPv4 is supported", c.Name)
	}
	ones, bits := subnet.Mask.Size()
	count := 1 << (bits - ones)
	// .0 is the network, the last address the broadcast: neither is a host.
	maxHost := count - 2
	if maxHost > 254 {
		maxHost = 254
	}
	for host := 2; host <= maxHost; host++ {
		ip := net.IPv4(base[0], base[1], base[2], byte(host))
		if !subnet.Contains(ip) || used[ip.String()] {
			continue
		}
		c.Boxes[box] = ip.String()
		return ip.String(), nil
	}
	return "", fmt.Errorf("network %q has no free address", c.Name)
}

// boxStillRunning answers what a leftover address has to be judged by: a
// detached box's parent exits right after it starts, so nobody in that process
// ever waits for the box. Its state on disk is the only witness left.
func boxStillRunning(name string) bool {
	dir := boxDir(name)
	if _, err := os.Stat(dir); err != nil {
		return false
	}
	if _, done := readExitCode(dir); done {
		return false
	}
	st, err := readBoxState(dir)
	if err != nil {
		return false
	}
	return boxAlive(st.PID) && boxIsProcess(st.PID, dir)
}

// pruneStale frees the addresses of boxes that are gone, and takes their veth
// with them. Called under the network lock, so the config it edits is the one
// that gets written back.
func pruneStale(c *netConfig) []string {
	var freed []string
	for name := range c.Boxes {
		if boxStillRunning(name) {
			continue
		}
		delete(c.Boxes, name)
		dropVeth(name)
		freed = append(freed, name)
	}
	return freed
}

// reconcileNet is the explicit form of the same thing, for a command that only
// looks: "narwal ps" should not leave a dead box's veth behind until the next
// start happens to clean up.
func reconcileNet(netName string) int {
	freed := 0
	if err := withNetLock(netName, func(c *netConfig) error {
		freed = len(pruneStale(c))
		return nil
	}); err != nil {
		return 0
	}
	if freed > 0 {
		if c, err := loadNetConfig(netName); err == nil {
			writeHosts(&c, boxesDir())
		}
	}
	return freed
}

// reconcileAllNets walks every configured network: the store is the only place
// that knows which ones exist.
func reconcileAllNets() {
	entries, err := os.ReadDir(netRoot())
	if err != nil {
		return
	}
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".json") {
			reconcileNet(strings.TrimSuffix(e.Name(), ".json"))
		}
	}
}

func releaseAddress(c *netConfig, box string) {
	delete(c.Boxes, box)
}

// gatewayFor is the first host address of a subnet: the bridge's address.
func gatewayFor(cidr string) (net.IP, error) {
	_, ipnet, err := net.ParseCIDR(cidr)
	if err != nil {
		return nil, err
	}
	gw := make(net.IP, len(ipnet.IP))
	copy(gw, ipnet.IP)
	gw[len(gw)-1]++
	return gw, nil
}

// subnetOwner names the other network that already uses this subnet, so two
// bridges cannot share one range and send each other's traffic astray.
func subnetOwner(except, subnet string) (string, error) {
	paths, err := filepath.Glob(filepath.Join(netRoot(), "*.json"))
	if err != nil {
		return "", err
	}
	for _, p := range paths {
		name := strings.TrimSuffix(filepath.Base(p), ".json")
		if name == except {
			continue
		}
		b, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		var c netConfig
		if err := json.Unmarshal(b, &c); err != nil {
			continue
		}
		if c.Subnet == subnet {
			return name, nil
		}
	}
	return "", nil
}

func renderHosts(c *netConfig) string {
	names := make([]string, 0, len(c.Boxes))
	for n := range c.Boxes {
		names = append(names, n)
	}
	sort.Strings(names)
	var b strings.Builder
	b.WriteString("# written by narwal for network " + c.Name + "\n")
	b.WriteString("127.0.0.1\tlocalhost\n")
	b.WriteString(c.Gateway + "\tgateway\n")
	for _, n := range names {
		// The box's own name first, then its aliases (the service names compose
		// uses), then the fixed suffixes.
		aliases := append([]string{n}, c.Aliases[n]...)
		b.WriteString(fmt.Sprintf("%s\t%s %s.box %s.narwal\n", c.Boxes[n], strings.Join(aliases, " "), n, n))
	}
	return b.String()
}

// writeHosts rewrites every box's hosts file. A running box has this file bind-
// mounted, so the content is truncated in place rather than replaced: a rename
// would leave the bind mount pointing at the old inode.
func writeHosts(c *netConfig, boxesDir string) error {
	text := renderHosts(c)
	for n := range c.Boxes {
		if n != filepath.Base(n) || n == "." || n == ".." {
			continue
		}
		p := filepath.Join(boxesDir, n, hostsFileName)
		if _, err := os.Stat(filepath.Dir(p)); err != nil {
			// No box directory, no box to tell names to.
			continue
		}
		f, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
		if err != nil {
			continue
		}
		f.WriteString(text)
		f.Close()
	}
	return nil
}

// waitNetReady blocks until the host has placed the box's veth, so that the
// program never starts without a network the caller asked for.
func waitNetReady(dir string, d time.Duration) error {
	deadline := time.Now().Add(d)
	for {
		if _, err := os.Stat(filepath.Join(dir, "net-ready")); err == nil {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("network not ready after %s: the host did not attach eth0", d)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// splitPort reads docker's -p [HOSTIP:]HOSTPORT:CONTAINERPORT[/tcp|/udp] and
// refuses the forms this build does not forward (UDP, host IP binding) with a
// sentence instead of quietly ignoring them.
func splitPort(spec string) (hostIP, hostPort, boxPort, proto string, err error) {
	proto = "tcp"
	if i := strings.LastIndexByte(spec, '/'); i >= 0 {
		proto, spec = spec[i+1:], spec[:i]
	}
	if proto != "tcp" {
		return "", "", "", "", fmt.Errorf("-p %q: only tcp is supported", spec)
	}
	parts := strings.Split(spec, ":")
	switch len(parts) {
	case 1:
		hostPort, boxPort = parts[0], parts[0]
	case 2:
		hostPort, boxPort = parts[0], parts[1]
	case 3:
		return "", "", "", "", fmt.Errorf("-p %q: binding a host IP is not supported", spec)
	default:
		return "", "", "", "", fmt.Errorf("-p %q: expected HOSTPORT:BOXPORT", spec)
	}
	if _, err := strconv.Atoi(hostPort); err != nil {
		return "", "", "", "", fmt.Errorf("-p %q: host port is not a number", spec)
	}
	if _, err := strconv.Atoi(boxPort); err != nil {
		return "", "", "", "", fmt.Errorf("-p %q: box port is not a number", spec)
	}
	return hostIP, hostPort, boxPort, proto, nil
}

// freeSubnet returns a subnet no other narwal network uses. Without this a new
// network silently took narwal0's 10.42.0.0/16, so both bridges carried the same
// gateway address and boxes ended up with duplicate IPs (measured 04.12.2026).
func freeSubnet(except string) (string, error) {
	var used []*net.IPNet
	paths, err := filepath.Glob(filepath.Join(netRoot(), "*.json"))
	if err != nil {
		return "", err
	}
	for _, p := range paths {
		name := strings.TrimSuffix(filepath.Base(p), ".json")
		if name == except {
			continue
		}
		b, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		var c netConfig
		if err := json.Unmarshal(b, &c); err != nil || c.Subnet == "" {
			continue
		}
		if _, ipnet, err := net.ParseCIDR(c.Subnet); err == nil {
			used = append(used, ipnet)
		}
	}
	// The bridge itself is the second witness: narwal0 has a config file only
	// after "net-init", but its bridge with 10.42.0.1 exists either way.
	if ifaces, err := net.Interfaces(); err == nil {
		for _, iface := range ifaces {
			addrs, err := iface.Addrs()
			if err != nil {
				continue
			}
			for _, a := range addrs {
				if ipnet, ok := a.(*net.IPNet); ok && ipnet.IP.To4() != nil {
					used = append(used, ipnet)
				}
			}
		}
	}
	for i := 42; i <= 200; i++ {
		cand := fmt.Sprintf("10.%d.0.0/16", i)
		_, ipnet, err := net.ParseCIDR(cand)
		if err != nil {
			continue
		}
		taken := false
		for _, u := range used {
			if ipnet.Contains(u.IP) || u.Contains(ipnet.IP) {
				taken = true
				break
			}
		}
		if !taken {
			return cand, nil
		}
	}
	return "", fmt.Errorf("no free subnet left for network %s; pass --subnet", except)
}
