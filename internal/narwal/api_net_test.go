//go:build linux

package narwal

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A tool asks what networks exist before it starts a box. narwal's bridge is
// the one net-init made, and it answers to docker's own name.
func TestAPINetworksListTheDefault(t *testing.T) {
	t.Setenv("NARWAL_ROOT", t.TempDir())
	c := defaultNetConfig(defaultNetName)
	c.Subnet, c.Gateway = "10.99.0.0/16", "10.99.0.1"
	if err := saveNetConfig(c); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(&apiServer{})
	defer srv.Close()

	resp, err := http.Get(srv.URL + "/networks")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var list []apiNetwork
	json.NewDecoder(resp.Body).Decode(&list)
	if len(list) != 1 || list[0].Name != "bridge" || list[0].Driver != "bridge" {
		t.Fatalf("networks = %+v", list)
	}
	if b, _ := json.Marshal(list[0].IPAM); !strings.Contains(string(b), "10.99.0.0/16") {
		t.Errorf("subnet missing: %s", b)
	}

	// By name and by id, and the same id twice.
	resp2, err := http.Get(srv.URL + "/networks/bridge")
	if err != nil {
		t.Fatal(err)
	}
	var one apiNetwork
	json.NewDecoder(resp2.Body).Decode(&one)
	resp2.Body.Close()
	if one.ID != list[0].ID || one.ID == "" {
		t.Errorf("inspect by name: id %q, list said %q", one.ID, list[0].ID)
	}

	// Creating a network is refused with the way to do it.
	resp3, err := http.Post(srv.URL+"/networks/create", "application/json", strings.NewReader(`{"Name":"x"}`))
	if err != nil {
		t.Fatal(err)
	}
	defer resp3.Body.Close()
	if resp3.StatusCode != http.StatusBadRequest {
		t.Errorf("network create: %d, want 400", resp3.StatusCode)
	}
	var e struct{ Message string }
	json.NewDecoder(resp3.Body).Decode(&e)
	if !strings.Contains(e.Message, "net-init") {
		t.Errorf("the refusal does not name net-init: %q", e.Message)
	}
}

// A bridge box needs the network to exist, and the ports travel into the spec
// the box is started from.
func TestAPICreateBridgeNeedsTheNetworkAndKeepsThePorts(t *testing.T) {
	t.Setenv("NARWAL_ROOT", t.TempDir())
	seedAPIImage(t, "alpine:3.20", `{"Config":{"Cmd":["/bin/sh"],"WorkingDir":"/"}}`)
	srv := httptest.NewServer(&apiServer{})
	defer srv.Close()

	body := `{"Image":"alpine:3.20","HostConfig":{"NetworkMode":"bridge","PortBindings":{"80/tcp":[{"HostIp":"","HostPort":"8080"}]}}}`
	resp, err := http.Post(srv.URL+"/containers/create?name=noport", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	msg := ""
	if resp.StatusCode == http.StatusBadRequest {
		var e struct{ Message string }
		json.NewDecoder(resp.Body).Decode(&e)
		msg = e.Message
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(msg, "net-init") {
		t.Fatalf("without a network: %d %q", resp.StatusCode, msg)
	}

	// Now the network exists.
	c := defaultNetConfig(defaultNetName)
	c.Subnet, c.Gateway = "10.98.0.0/16", "10.98.0.1"
	if err := saveNetConfig(c); err != nil {
		t.Fatal(err)
	}
	resp2, err := http.Post(srv.URL+"/containers/create?name=netbox", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	resp2.Body.Close()
	if resp2.StatusCode != http.StatusCreated {
		t.Fatalf("create with a network: %d", resp2.StatusCode)
	}
	spec, ok := readSpecOf(boxDir("netbox"))
	if !ok {
		t.Fatal("no spec.json")
	}
	if spec.Net != "boxnet" || spec.NetName != defaultNetName {
		t.Errorf("spec net %q/%q", spec.Net, spec.NetName)
	}
	if len(spec.Ports) != 1 || spec.Ports[0] != "8080:80" {
		t.Errorf("spec ports %v", spec.Ports)
	}
	// The address is taken at start, not at create: nothing is reserved yet.
	if spec.NetIP != "" {
		t.Errorf("create reserved an address already: %q", spec.NetIP)
	}
	_ = os.RemoveAll(filepath.Join(storeRoot(), "boxes", "netbox"))
}
