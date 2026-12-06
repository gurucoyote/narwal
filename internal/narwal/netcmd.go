//go:build linux

package narwal

import (
	"fmt"
	"net"
	"os"
	"strings"
)

// runNetInit is "narwal net-init": the one step that needs root. It creates the
// bridge, and only with --egress also forwarding and the single masquerade
// rule. Running it twice changes nothing.
func runNetInit(args []string, stdout, stderr *os.File) int {
	name, egress, subnet := defaultNetName, false, ""
	for i := 0; i < len(args); i++ {
		if v, ok := flagValue(args, &i, "--net", ""); ok {
			name = v
			continue
		}
		if v, ok := flagValue(args, &i, "--subnet", ""); ok {
			subnet = v
			continue
		}
		switch args[i] {
		case "--egress":
			egress = true
		default:
			fmt.Fprintf(stderr, "narwal net-init: unknown flag %q\n", args[i])
			return 2
		}
	}
	if err := validName("network", name); err != nil {
		fmt.Fprintf(stderr, "narwal net-init: %v\n", err)
		return 2
	}
	if os.Geteuid() != 0 {
		fmt.Fprintln(stderr, "narwal net-init needs CAP_NET_ADMIN on the host; run it as root once")
		return 1
	}
	if err := netInit(name, subnet, egress); err != nil {
		fmt.Fprintf(stderr, "narwal net-init: %v\n", err)
		return 1
	}
	c, _ := loadNetConfig(name)
	fmt.Fprintf(stdout, "network %s ready: bridge %s, gateway %s\n", c.Name, c.Bridge, c.Gateway)
	return 0
}

// runNetDown removes a network's bridge; it refuses while boxes are on it.
func runNetDown(args []string, stdout, stderr *os.File) int {
	name := defaultNetName
	for i := 0; i < len(args); i++ {
		if v, ok := flagValue(args, &i, "--net", ""); ok {
			name = v
			continue
		}
		fmt.Fprintf(stderr, "narwal net-down: unknown flag %q\n", args[i])
		return 2
	}
	if os.Geteuid() != 0 {
		fmt.Fprintln(stderr, "narwal net-down needs CAP_NET_ADMIN on the host; run it as root")
		return 1
	}
	if err := netDown(name); err != nil {
		fmt.Fprintf(stderr, "narwal net-down: %v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "network %s removed\n", name)
	return 0
}

// runNetwork is "narwal network ls|create|rm".
func runNetwork(args []string, stdout, stderr *os.File) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "narwal network: usage: narwal network ls|create NAME [--subnet CIDR]|rm NAME")
		return 2
	}
	sub := args[0]
	rest := args[1:]
	switch sub {
	case "ls", "list":
		jsonOut := false
		for i := 0; i < len(rest); i++ {
			switch a := rest[i]; {
			case a == "--format" && i+1 < len(rest):
				i++
				jsonOut = rest[i] == "json"
			case strings.HasPrefix(a, "--format="):
				jsonOut = strings.TrimPrefix(a, "--format=") == "json"
			}
		}
		nets, err := listNetworks()
		if err != nil {
			fmt.Fprintf(stderr, "narwal network: %v\n", err)
			return 1
		}
		for _, c := range nets {
			if jsonOut {
				entry := map[string]any{
					"Name": c.Name, "Driver": "bridge", "Bridge": c.Bridge,
					"Subnet": c.Subnet, "Gateway": c.Gateway,
					"Egress": c.Egress, "Boxes": len(c.Boxes),
				}
				printJSONLine(stdout, entry)
				continue
			}
			fmt.Fprintf(stdout, "%-16s %-16s %-18s %-15s %d\n", c.Name, c.Bridge, c.Subnet, c.Gateway, len(c.Boxes))
		}
		return 0
	case "create":
		if len(rest) == 0 {
			fmt.Fprintln(stderr, "narwal network create: name a network")
			return 2
		}
		name := rest[0]
		if err := validName("network", name); err != nil {
			fmt.Fprintf(stderr, "narwal network create: %v\n", err)
			return 2
		}
		c := defaultNetConfig(name)
		subnetGiven := false
		for i := 1; i < len(rest); i++ {
			if v, ok := flagValue(rest, &i, "--subnet", ""); ok {
				subnetGiven = true
				c.Subnet = v
				_, subnet, err := net.ParseCIDR(v)
				if err != nil {
					fmt.Fprintf(stderr, "narwal network create: %v\n", err)
					return 2
				}
				first := subnet.IP.To4()
				if first == nil {
					fmt.Fprintln(stderr, "narwal network create: only IPv4 is supported")
					return 2
				}
				c.Gateway = net.IPv4(first[0], first[1], first[2], first[3]+1).String()
				continue
			}
			if v, ok := flagValue(rest, &i, "--gateway", ""); ok {
				c.Gateway = v
				continue
			}
			fmt.Fprintf(stderr, "narwal network create: unknown flag %q\n", rest[i])
			return 2
		}
		if _, err := os.Stat(netConfigPath(name)); err == nil {
			fmt.Fprintf(stderr, "narwal network create: network %q exists already\n", name)
			return 1
		}
		// A new network without --subnet takes the next free one. Taking narwal0's
		// 10.42.0.0/16 made both bridges answer on 10.42.0.1 and boxes ended up
		// with duplicate addresses (measured 04.12.2026).
		if !subnetGiven {
			sub, err := freeSubnet(name)
			if err != nil {
				fmt.Fprintf(stderr, "narwal network create: %v\n", err)
				return 1
			}
			gw, err := gatewayFor(sub)
			if err != nil {
				fmt.Fprintf(stderr, "narwal network create: %v\n", err)
				return 1
			}
			c.Subnet, c.Gateway = sub, gw.String()
		}
		if _, _, err := c.parseNet(); err != nil {
			fmt.Fprintf(stderr, "narwal network create: %v\n", err)
			return 2
		}
		if err := saveNetConfig(c); err != nil {
			fmt.Fprintf(stderr, "narwal network create: %v\n", err)
			return 1
		}
		// The bridge is the part that needs root. As root it is built here, so a
		// created network is usable at once; otherwise the one root step is named.
		if os.Geteuid() == 0 {
			if err := netInit(name, "", false); err != nil {
				fmt.Fprintf(stderr, "narwal network create: %v\n", err)
				return 1
			}
		} else {
			fmt.Fprintf(stdout, "%s (bridge not built: run \"narwal net-init --net %s\" once as root)\n", name, name)
			return 0
		}
		fmt.Fprintln(stdout, name)
		return 0
	case "rm":
		if len(rest) != 1 {
			fmt.Fprintln(stderr, "narwal network rm: usage: narwal network rm NAME")
			return 2
		}
		if os.Geteuid() != 0 {
			fmt.Fprintln(stderr, "narwal network rm needs CAP_NET_ADMIN on the host; run it as root")
			return 1
		}
		if err := netDown(rest[0]); err != nil {
			fmt.Fprintf(stderr, "narwal network rm: %v\n", err)
			return 1
		}
		fmt.Fprintln(stdout, rest[0])
		return 0
	default:
		fmt.Fprintf(stderr, "narwal network: unknown command %q\n", sub)
		return 2
	}
}
