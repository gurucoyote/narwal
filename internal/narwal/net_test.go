//go:build linux

package narwal

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestAllocateGivesLowestFreeAddress pins the rule two parallel starts depend
// on: .1 is the gateway, addresses start at .2, a released address is reused
// first, and one box never gets two.
func TestAllocateGivesLowestFreeAddress(t *testing.T) {
	c := defaultNetConfig(defaultNetName)
	if _, _, err := c.parseNet(); err != nil {
		t.Fatal(err)
	}
	ip1, err := allocate(&c, "b1")
	if err != nil {
		t.Fatal(err)
	}
	ip2, err := allocate(&c, "b2")
	if err != nil {
		t.Fatal(err)
	}
	if ip1 != "10.42.0.2" || ip2 != "10.42.0.3" {
		t.Fatalf("allocated %s and %s, want 10.42.0.2 and 10.42.0.3", ip1, ip2)
	}
	if again, _ := allocate(&c, "b1"); again != ip1 {
		t.Errorf("a second allocation for b1 moved it from %s to %s", ip1, again)
	}
	releaseAddress(&c, "b1")
	if ip3, _ := allocate(&c, "b3"); ip3 != "10.42.0.2" {
		t.Errorf("a freed address was not reused: b3 got %s", ip3)
	}
	for name, ip := range c.Boxes {
		if ip == c.Gateway {
			t.Errorf("%s was given the gateway address", name)
		}
	}
}

// TestAllocateNeverHandsOutBroadcast: a /29 has .0 network and .7 broadcast;
// a box with .7 would collide with every broadcast on the subnet.
func TestAllocateNeverHandsOutBroadcast(t *testing.T) {
	c := defaultNetConfig("small")
	c.Subnet = "10.9.0.0/29"
	c.Gateway = "10.9.0.1"
	seen := map[string]bool{}
	for i := 0; i < 5; i++ {
		ip, err := allocate(&c, "b"+string(rune('a'+i)))
		if err != nil {
			break
		}
		seen[ip] = true
	}
	if seen["10.9.0.7"] || seen["10.9.0.0"] {
		t.Errorf("broadcast or network address was allocated: %v", seen)
	}
	if len(seen) != 5 {
		t.Errorf("only %d of 5 host addresses were handed out: %v", len(seen), seen)
	}
	if _, err := allocate(&c, "overflow"); err == nil {
		t.Error("a full subnet still handed out an address")
	}
}

func TestParseNetRejectsBadPairs(t *testing.T) {
	cases := []struct {
		name            string
		subnet, gateway string
	}{
		{"gateway outside", "10.42.0.0/24", "10.43.0.1"},
		{"bad subnet", "10.42.0.0", "10.42.0.1"},
		{"gateway not an IP", "10.42.0.0/24", "gw"},
		{"too small", "10.42.0.0/31", "10.42.0.1"},
	}
	for _, c := range cases {
		cfg := defaultNetConfig("x")
		cfg.Subnet, cfg.Gateway = c.subnet, c.gateway
		if _, _, err := cfg.parseNet(); err == nil {
			t.Errorf("%s: parseNet accepted subnet %s with gateway %s", c.name, c.subnet, c.gateway)
		}
	}
}

// TestRenderHostsIsTheNameService: the file is what makes "ping b2" work, so
// the three names and the gateway have to be in it, sorted, for every box.
func TestRenderHostsIsTheNameService(t *testing.T) {
	c := defaultNetConfig(defaultNetName)
	c.Boxes = map[string]string{"b2": "10.42.0.3", "b1": "10.42.0.2"}
	got := renderHosts(&c)
	for _, want := range []string{
		"10.42.0.1\tgateway",
		"10.42.0.2\tb1 b1.box b1.narwal",
		"10.42.0.3\tb2 b2.box b2.narwal",
		"127.0.0.1\tlocalhost",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("hosts file lacks %q:\n%s", want, got)
		}
	}
	if strings.Index(got, "b1 b1.box") > strings.Index(got, "b2 b2.box") {
		t.Errorf("entries are not sorted by name:\n%s", got)
	}
}

// TestWriteHostsKeepsTheInode: a running box has this file bind-mounted, so a
// rename would leave the mount pointing at the old inode and the box would see
// an outdated name list forever.
func TestWriteHostsKeepsTheInode(t *testing.T) {
	root := newStore(t)
	c := defaultNetConfig(defaultNetName)
	c.Boxes = map[string]string{"b1": "10.42.0.2"}
	if err := os.MkdirAll(filepath.Join(root, "boxes", "b1"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := writeHosts(&c, boxesDir()); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(root, "boxes", "b1", "hosts")
	// A running box holds this file open (it is bind-mounted). Reading through
	// that handle is what the box sees: if the file was replaced, the handle
	// still points at the old text.
	open, err := os.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer open.Close()
	before, err := open.Stat()
	if err != nil {
		t.Fatal(err)
	}
	c.Boxes["b2"] = "10.42.0.3"
	if err := writeHosts(&c, boxesDir()); err != nil {
		t.Fatal(err)
	}
	after, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	seen, err := io.ReadAll(open)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(seen), "b2 b2.box") {
		t.Errorf("a box holding the file open does not see the new name (inode changed: %v, size %d -> %d):\n%s",
			!os.SameFile(before, after), before.Size(), after.Size(), seen)
	}
}

// TestSplitPort pins the -p forms docker accepts and the ones this build
// refuses instead of ignoring.
func TestSplitPort(t *testing.T) {
	good := []struct {
		in, hostPort, boxPort string
	}{
		{"8080:80", "8080", "80"},
		{"80", "80", "80"},
		{"8080:80/tcp", "8080", "80"},
	}
	for _, c := range good {
		_, hp, bp, proto, err := splitPort(c.in)
		if err != nil || hp != c.hostPort || bp != c.boxPort || proto != "tcp" {
			t.Errorf("splitPort(%q) = %q %q %q %v", c.in, hp, bp, proto, err)
		}
	}
	bad := []string{"8080:80/udp", "127.0.0.1:8080:80", "abc:80", "80:abc", "1:2:3:4"}
	for _, in := range bad {
		if _, _, _, _, err := splitPort(in); err == nil {
			t.Errorf("splitPort(%q) accepted a form this build cannot forward", in)
		}
	}
}

// TestWithNetLockAllocatesUniqueAddresses is the claim that matters under
// parallel starts: eight goroutines, eight distinct addresses, no lost update.
func TestWithNetLockAllocatesUniqueAddresses(t *testing.T) {
	newStore(t)
	const n = 8
	got := make([]string, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			err := withNetLock(defaultNetName, func(c *netConfig) error {
				ip, err := allocate(c, "g"+string(rune('a'+i)))
				got[i] = ip
				return err
			})
			if err != nil {
				t.Errorf("goroutine %d: %v", i, err)
			}
		}(i)
	}
	wg.Wait()
	seen := map[string]bool{}
	for _, ip := range got {
		if ip == "" {
			t.Fatal("an allocation came back empty")
		}
		if seen[ip] {
			t.Fatalf("two boxes got %s: %v", ip, got)
		}
		seen[ip] = true
	}
}

// TestWaitNetReadyWaitsForTheHostSide: the box must not run its program before
// the host placed its veth, and it must fail loudly instead of waiting forever.
func TestWaitNetReadyWaitsForTheHostSide(t *testing.T) {
	dir := t.TempDir()
	go func() {
		time.Sleep(100 * time.Millisecond)
		os.WriteFile(filepath.Join(dir, "net-ready"), []byte("1\n"), 0o644)
	}()
	if err := waitNetReady(dir, 2*time.Second); err != nil {
		t.Fatalf("waitNetReady returned before the file appeared: %v", err)
	}
	empty := t.TempDir()
	if err := waitNetReady(empty, 150*time.Millisecond); err == nil {
		t.Fatal("waitNetReady gave up silently when the host side never arrived")
	}
}

// TestGatewayForIsTheFirstHost: two networks must not share a subnet, and the
// gateway is simply .1 of that subnet.
func TestGatewayForIsTheFirstHost(t *testing.T) {
	cases := map[string]string{
		"10.77.0.0/16":   "10.77.0.1",
		"10.9.8.0/24":    "10.9.8.1",
		"192.168.7.0/24": "192.168.7.1",
	}
	for cidr, want := range cases {
		gw, err := gatewayFor(cidr)
		if err != nil {
			t.Errorf("gatewayFor(%q): %v", cidr, err)
			continue
		}
		if gw.String() != want {
			t.Errorf("gatewayFor(%q) = %s, want %s", cidr, gw, want)
		}
	}
	if _, err := gatewayFor("keins"); err == nil {
		t.Error("gatewayFor accepted a broken subnet")
	}
}

// TestSubnetOwnerSeesTheOtherNetwork is the check that stops two bridges from
// sharing 10.42.0.0/16 and routing each other's traffic into the wrong one.
func TestSubnetOwnerSeesTheOtherNetwork(t *testing.T) {
	newStore(t)
	if err := saveNetConfig(defaultNetConfig(defaultNetName)); err != nil {
		t.Fatal(err)
	}
	other, err := subnetOwner("bolt0", "10.42.0.0/16")
	if err != nil {
		t.Fatal(err)
	}
	if other != defaultNetName {
		t.Errorf("subnetOwner = %q, want %q", other, defaultNetName)
	}
	if own, _ := subnetOwner(defaultNetName, "10.42.0.0/16"); own != "" {
		t.Errorf("a network was reported as the owner of its own subnet: %q", own)
	}
	if free, _ := subnetOwner("bolt0", "10.77.0.0/16"); free != "" {
		t.Errorf("a free subnet was reported as used by %q", free)
	}
}

// TestBoxMACKeepsARestartReachable: the MAC must be stable for one box and
// differ between boxes, and it must be locally administered unicast (02:...).
func TestBoxMACKeepsARestartReachable(t *testing.T) {
	a := boxMAC("bolt0", "n2")
	if again := boxMAC("bolt0", "n2"); again.String() != a.String() {
		t.Errorf("the same box got two MACs: %s and %s", a, again)
	}
	if other := boxMAC("bolt0", "n1"); other.String() == a.String() {
		t.Errorf("two boxes share the MAC %s", a)
	}
	if boxMAC("narwal0", "n2").String() == a.String() {
		t.Error("the same box name in two networks got one MAC")
	}
	if len(a) != 6 || a[0] != 0x02 {
		t.Errorf("MAC %s is not a locally administered unicast address", a)
	}
}
