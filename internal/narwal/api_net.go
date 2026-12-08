//go:build linux

package narwal

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// networks is the read-only half of docker's network API: a tool asks what
// exists before it starts a box. narwal's networks are the ones "narwal
// net-init" made, and its bridge is what a box on "boxnet" runs in. Creating a
// network would mean configuring a bridge and a subnet as root, which the CLI
// does with net-init, so that request is refused with the reason instead of
// being answered with a network that does not exist.

type apiNetwork struct {
	Name       string            `json:"Name"`
	ID         string            `json:"Id"`
	Created    string            `json:"Created,omitempty"`
	Scope      string            `json:"Scope"`
	Driver     string            `json:"Driver"`
	EnableIPv6 bool              `json:"EnableIPv6"`
	IPAM       map[string]any    `json:"IPAM"`
	Internal   bool              `json:"Internal"`
	Attachable bool              `json:"Attachable"`
	Ingress    bool              `json:"Ingress"`
	ConfigFrom map[string]any    `json:"ConfigFrom"`
	ConfigOnly bool              `json:"ConfigOnly"`
	Containers map[string]any    `json:"Containers"`
	Options    map[string]string `json:"Options"`
	Labels     map[string]string `json:"Labels"`
}

// apiNetworks lists what exists. docker's own "bridge" name is what narwal's
// default network answers to, so a tool that names "bridge" finds it.
func apiNetworks() []apiNetwork {
	var out []apiNetwork
	dir := filepath.Join(storeRoot(), "net")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return []apiNetwork{}
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".json") {
			names = append(names, strings.TrimSuffix(e.Name(), ".json"))
		}
	}
	sort.Strings(names)
	for _, name := range names {
		c, err := loadNetConfig(name)
		if err != nil || c.Subnet == "" {
			continue
		}
		_, mask, err := net.ParseCIDR(c.Subnet)
		if err != nil {
			continue
		}
		shown := name
		if name == defaultNetName {
			shown = "bridge"
		}
		out = append(out, apiNetwork{
			Name: shown, ID: apiNetID(name), Scope: "local", Driver: "bridge",
			IPAM: map[string]any{
				"Driver": "default",
				"Options": map[string]string{
					"subnet":  c.Subnet,
					"gateway": c.Gateway,
				},
				"Config": []map[string]string{{
					"Subnet":  c.Subnet,
					"Gateway": c.Gateway,
					"Mask":    fmt.Sprint(net.IP(mask.Mask).String()),
				}},
			},
			Containers: map[string]any{},
			Options:    map[string]string{},
			Labels:     map[string]string{},
		})
	}
	return out
}

// apiNetID is a stable full-length id for a network name: a tool that lists and
// then inspects one needs the same answer twice.
func apiNetID(name string) string {
	sum := sha256.Sum256([]byte("narwal-network:" + name))
	return hex.EncodeToString(sum[:])
}

// serveNetworks answers GET /networks and GET /networks/{id}, and refuses
// everything that would have to build a network.
func (s *apiServer) serveNetworks(w http.ResponseWriter, r *http.Request, rest string) {
	switch r.Method {
	case http.MethodGet:
		list := apiNetworks()
		rest = strings.Trim(rest, "/")
		if rest == "" {
			apiJSON(w, list)
			return
		}
		for _, n := range list {
			if n.ID == rest || n.Name == rest {
				apiJSON(w, n)
				return
			}
		}
		apiError(w, http.StatusNotFound, fmt.Sprintf("network %s not found", rest))
	case http.MethodPost:
		apiError(w, http.StatusBadRequest, "narwal does not create networks through the API: a network is a bridge with a subnet and needs root, so it is made once with \"narwal net-init --net NAME\" and then used with NetworkMode \"bridge\"")
	default:
		apiError(w, http.StatusMethodNotAllowed, "networks are listed and inspected, not changed")
	}
}
