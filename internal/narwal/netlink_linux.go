//go:build linux

package narwal

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/vishvananda/netlink"
)

// This file is the kernel side of the box network: a bridge in the host
// namespace, one veth pair per box, and nothing else. It deliberately does not
// use the ip command (akmesh's own ip cannot create a veth pair today) and does
// not shell out for anything except the one masquerade rule an egress network
// needs.

func linkNotFound(err error) bool {
	var nf netlink.LinkNotFoundError
	return errors.As(err, &nf) || strings.Contains(fmt.Sprint(err), "not found")
}

// ensureBridge creates the network's bridge if it is missing, gives it the
// gateway address and brings it up. Idempotent: net-init twice changes nothing.
func ensureBridge(c netConfig) error {
	subnet, gwIP, err := c.parseNet()
	if err != nil {
		return err
	}
	h, err := netlink.NewHandle()
	if err != nil {
		return err
	}
	defer h.Close()

	br, err := h.LinkByName(c.Bridge)
	if err != nil {
		if !linkNotFound(err) {
			return err
		}
		br = &netlink.Bridge{LinkAttrs: netlink.LinkAttrs{Name: c.Bridge}}
		if err := h.LinkAdd(br); err != nil {
			return fmt.Errorf("create bridge %s: %w", c.Bridge, err)
		}
	}
	if err := h.LinkSetUp(br); err != nil {
		return fmt.Errorf("up %s: %w", c.Bridge, err)
	}
	addr := &netlink.Addr{IPNet: &net.IPNet{IP: gwIP, Mask: subnet.Mask}}
	if err := h.AddrAdd(br, addr); err != nil && !strings.Contains(fmt.Sprint(err), "file exists") {
		return fmt.Errorf("address %s on %s: %w", c.Gateway, c.Bridge, err)
	}
	return nil
}

// boxMAC is the box end's MAC, derived from network and box name. A restart
// therefore keeps the same MAC, and the ARP caches of the other boxes stay
// valid: a fresh random MAC would send their packets to an address that is gone
// and would look like "n2 is unreachable after start" for the first seconds.
func boxMAC(netName, box string) net.HardwareAddr {
	sum := sha256.Sum256([]byte(netName + "/" + box))
	// 02: locally administered, unicast, stable.
	return net.HardwareAddr{0x02, sum[0], sum[1], sum[2], sum[3], sum[4]}
}

// hostVethName is the name of the host end of a box's veth. It is derived from
// the box name so that a leftover can be found and removed even after a crash.
func hostVethName(box string) string {
	return "nv" + shortID(box)[:12]
}

// attachVeth puts the box on the bridge: the pair is created with its peer
// directly inside the box's network namespace, so no setns and no rename race.
func attachVeth(box, ip string, pid int, c netConfig) error {
	h, err := netlink.NewHandle()
	if err != nil {
		return err
	}
	defer h.Close()

	br, err := h.LinkByName(c.Bridge)
	if err != nil {
		return fmt.Errorf("bridge %s: %w (run narwal net-init once)", c.Bridge, err)
	}
	name := hostVethName(box)
	if old, err := h.LinkByName(name); err == nil {
		h.LinkDel(old)
	}
	hostEnd := &netlink.Veth{
		LinkAttrs:        netlink.LinkAttrs{Name: name},
		PeerName:         boxIface,
		PeerHardwareAddr: boxMAC(c.Name, box),
		PeerNamespace:    netlink.NsPid(pid),
	}
	if err := h.LinkAdd(hostEnd); err != nil {
		return fmt.Errorf("create veth for %s: %w (need CAP_NET_ADMIN on the host)", box, err)
	}
	link, err := h.LinkByName(name)
	if err != nil {
		return err
	}
	if err := h.LinkSetMaster(link, br); err != nil {
		h.LinkDel(link)
		return fmt.Errorf("attach %s to %s: %w", name, c.Bridge, err)
	}
	if err := h.LinkSetUp(link); err != nil {
		h.LinkDel(link)
		return err
	}
	// A previous box may have held this address; a stale neighbour entry would
	// keep the host sending to a MAC that is gone. Flushing it is best effort.
	if br, err := h.LinkByName(c.Bridge); err == nil {
		if ip := net.ParseIP(ip); ip != nil {
			h.NeighDel(&netlink.Neigh{LinkIndex: br.Attrs().Index, IP: ip})
		}
	}
	return nil
}

// detachVeth removes the host end, which removes the pair. A missing link is
// not an error: a crash leaves nothing behind that a stop has to fail on.
func detachVeth(dir string) {
	name := readTrimmed(filepath.Join(dir, "veth"))
	if name == "" {
		return
	}
	h, err := netlink.NewHandle()
	if err != nil {
		return
	}
	defer h.Close()
	if link, err := h.LinkByName(name); err == nil {
		h.LinkDel(link)
	}
	os.Remove(filepath.Join(dir, "veth"))
}

// dropVeth removes the host end of a box's pair by its name, for the case where
// the box directory is already gone and only the interface is left.
func dropVeth(box string) {
	name := hostVethName(box)
	h, err := netlink.NewHandle()
	if err != nil {
		return
	}
	defer h.Close()
	if link, err := h.LinkByName(name); err == nil {
		h.LinkDel(link)
	}
}

// configureBoxNet runs inside the box, as PID 1 of its namespaces: give eth0
// the reserved address and a default route to the bridge. The interface itself
// was created by the parent.
func configureBoxNet(spec runSpec) error {
	c, err := loadNetConfig(spec.NetName)
	if err != nil {
		return err
	}
	subnet, gwIP, err := c.parseNet()
	if err != nil {
		return err
	}
	ip := net.ParseIP(spec.NetIP)
	if ip == nil {
		return fmt.Errorf("network: %q is not an address", spec.NetIP)
	}
	h, err := netlink.NewHandle()
	if err != nil {
		return err
	}
	defer h.Close()
	dev, err := h.LinkByName(boxIface)
	if err != nil {
		return fmt.Errorf("network: %s did not appear: %w", boxIface, err)
	}
	if err := h.AddrAdd(dev, &netlink.Addr{IPNet: &net.IPNet{IP: ip, Mask: subnet.Mask}}); err != nil &&
		!strings.Contains(fmt.Sprint(err), "file exists") {
		return fmt.Errorf("network: address %s: %w", spec.NetIP, err)
	}
	if err := h.LinkSetUp(dev); err != nil {
		return fmt.Errorf("network: up %s: %w", boxIface, err)
	}
	if err := h.RouteAdd(&netlink.Route{LinkIndex: dev.Attrs().Index, Gw: gwIP}); err != nil &&
		!strings.Contains(fmt.Sprint(err), "file exists") {
		return fmt.Errorf("network: default route: %w", err)
	}
	return nil
}

// netInit is the one-time step: root creates the bridge, optionally turns on
// forwarding and the single masquerade rule. Idempotent.
func netInit(name, subnet string, egress bool) error {
	var c netConfig
	if err := withNetLock(name, func(c *netConfig) error {
		if subnet == "" {
			if _, err := os.Stat(netConfigPath(name)); os.IsNotExist(err) {
				sub, err := freeSubnet(name)
				if err != nil {
					return err
				}
				gw, err := gatewayFor(sub)
				if err != nil {
					return err
				}
				c.Subnet, c.Gateway = sub, gw.String()
			}
		}
		if subnet != "" {
			if _, _, err := net.ParseCIDR(subnet); err != nil {
				return fmt.Errorf("subnet %q: %v", subnet, err)
			}
			// Two networks on one subnet route each other's traffic into the
			// wrong bridge, and it looks like a broken box instead of a
			// configuration mistake. Refuse it here.
			if other, err := subnetOwner(name, subnet); err == nil && other != "" {
				return fmt.Errorf("subnet %s is already used by network %s; pass a different --subnet", subnet, other)
			}
			gw, err := gatewayFor(subnet)
			if err != nil {
				return err
			}
			c.Subnet, c.Gateway = subnet, gw.String()
		}
		if _, _, err := c.parseNet(); err != nil {
			return err
		}
		c.Egress = egress
		return nil
	}); err != nil {
		return err
	}
	c, err := loadNetConfig(name)
	if err != nil {
		return err
	}
	if err := ensureBridge(c); err != nil {
		return err
	}
	// With forwarding on, the host would route one network into the other: a box
	// in narwal0 reached a box in testnet2 (measured 04.12.2026). One DROP pair
	// per pair of bridges keeps the networks apart and says exactly what it does.
	if err := isolateNetworks(c); err != nil {
		return err
	}
	if !egress {
		return nil
	}
	if err := os.WriteFile("/proc/sys/net/ipv4/ip_forward", []byte("1\n"), 0o644); err != nil {
		return fmt.Errorf("enable ip_forward: %w", err)
	}
	// Exactly one rule, and it is checked before it is added.
	rule := []string{"-t", "nat", "-C", "POSTROUTING", "-s", c.Subnet, "!", "-o", c.Bridge, "-j", "MASQUERADE"}
	if exec.Command("iptables", rule...).Run() == nil {
		return nil
	}
	add := []string{"-t", "nat", "-A", "POSTROUTING", "-s", c.Subnet, "!", "-o", c.Bridge, "-j", "MASQUERADE"}
	out, err := exec.Command("iptables", add...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("add masquerade rule: %v: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// netDown removes the bridge. It refuses while boxes are allocated, because
// their names would then point at an address nobody owns.
func netDown(name string) error {
	c, err := loadNetConfig(name)
	if err != nil {
		return err
	}
	if len(c.Boxes) > 0 {
		return fmt.Errorf("network %q still has %d box(es); remove them first", name, len(c.Boxes))
	}
	h, err := netlink.NewHandle()
	if err != nil {
		return err
	}
	defer h.Close()
	if br, err := h.LinkByName(c.Bridge); err == nil {
		// The ports go first: a deleted bridge leaves its veths behind, and a
		// leftover veth in the host namespace is a trace we do not want.
		for box := range c.Boxes {
			if l, err := h.LinkByName(hostVethName(box)); err == nil {
				h.LinkDel(l)
			}
		}
		// The isolation rules for this bridge are ours as well.
		dropIsolationRules(c.Bridge)
		if err := h.LinkDel(br); err != nil {
			return fmt.Errorf("delete bridge %s: %w", c.Bridge, err)
		}
	}
	if c.Egress {
		// The rule was ours; leaving it behind would be a host trace.
		rule := []string{"-t", "nat", "-C", "POSTROUTING", "-s", c.Subnet, "!", "-o", c.Bridge, "-j", "MASQUERADE"}
		if exec.Command("iptables", rule...).Run() == nil {
			del := append([]string{"-t", "nat", "-D"}, rule[3:]...)
			exec.Command("iptables", del...).Run()
		}
	}
	os.Remove(netConfigPath(name))
	return nil
}

// listNetworks is what "narwal network ls" shows.
func listNetworks() ([]netConfig, error) {
	entries, err := os.ReadDir(netRoot())
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var out []netConfig
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		c, err := loadNetConfig(strings.TrimSuffix(e.Name(), ".json"))
		if err != nil {
			continue
		}
		out = append(out, c)
	}
	return out, nil
}

// isolateNetworks drops traffic between this network's bridge and every other
// narwal bridge, in both directions. Traffic on one bridge never passes FORWARD,
// so a single network keeps talking to itself.
func isolateNetworks(c netConfig) error {
	others, err := otherBridges(c.Bridge)
	if err != nil {
		return err
	}
	for _, b := range others {
		for _, dir := range [][2]string{{c.Bridge, b}, {b, c.Bridge}} {
			rule := []string{"-C", "FORWARD", "-i", dir[0], "-o", dir[1], "-j", "DROP"}
			if exec.Command("iptables", rule...).Run() == nil {
				continue
			}
			add := []string{"-A", "FORWARD", "-i", dir[0], "-o", dir[1], "-j", "DROP"}
			if out, err := exec.Command("iptables", add...).CombinedOutput(); err != nil {
				return fmt.Errorf("separate %s from %s: %v: %s", dir[0], dir[1], err, strings.TrimSpace(string(out)))
			}
		}
	}
	return nil
}

// dropIsolationRules removes the DROP pairs that mention this bridge: a network
// that is gone must not leave rules behind that nobody can explain.
func dropIsolationRules(bridge string) {
	others, err := otherBridges(bridge)
	if err != nil {
		return
	}
	for _, b := range others {
		for _, dir := range [][2]string{{bridge, b}, {b, bridge}} {
			exec.Command("iptables", "-D", "FORWARD", "-i", dir[0], "-o", dir[1], "-j", "DROP").Run()
		}
	}
}

// otherBridges returns the narwal bridges that are not this one: those in the
// network configs and those the host actually has.
func otherBridges(self string) ([]string, error) {
	seen := map[string]bool{self: true}
	var out []string
	paths, err := filepath.Glob(filepath.Join(netRoot(), "*.json"))
	if err != nil {
		return nil, err
	}
	for _, p := range paths {
		name := strings.TrimSuffix(filepath.Base(p), ".json")
		c, err := loadNetConfig(name)
		if err != nil || c.Bridge == "" || seen[c.Bridge] {
			continue
		}
		seen[c.Bridge] = true
		out = append(out, c.Bridge)
	}
	if ifaces, err := net.Interfaces(); err == nil {
		for _, i := range ifaces {
			if strings.HasPrefix(i.Name, "nw") && !seen[i.Name] {
				seen[i.Name] = true
				out = append(out, i.Name)
			}
		}
	}
	return out, nil
}
