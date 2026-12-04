// Copyright 2026 Nokia
// Licensed under the BSD 3-Clause License.
// SPDX-License-Identifier: BSD-3-Clause

package nokia_cvsr

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
)

const (
	// maxM20vMDAs is the maximum number of 20-port I/O MDAs of a VSR-I.
	maxM20vMDAs = 4
	// maxMDAs is the number of MDA slots (1..4) of the virtual IOM of a VSR-I.
	maxMDAs = 4
	// portsPerM20v is the number of ports of one m20-v MDA.
	portsPerM20v = 20

	defaultMDAs = "m20-v,isa-tunnel-v"
)

var (
	// MDA types the cVSR container image accepts (see /opt/nokia/entrypoint).
	validMDAs = []string{"m20-v", "isa-aa-v", "isa-bb-v", "isa-tunnel-v"}

	validDeploymentModels = []string{"", "high-packet-touch", "queue-scale", "route-reflector"}

	// the emulated system secret is a 12..128 character string of a restricted charset.
	secretRegexp = regexp.MustCompile(`^[A-Za-z0-9!@#$%^&*]{12,128}$`)

	dataIfaceRegexp = regexp.MustCompile(`^eth(\d+)$`)

	// portAliasRegexp matches SR OS port names of the integrated VSR-I: <card>/<mda>/<port>.
	portAliasRegexp = regexp.MustCompile(`^(?P<slot>\d+)/(?P<mda>\d+)/(?P<port>\d+)$`)
)

// valuesCfg is the JSON document the cVSR entrypoint reads from /nokia/config/values.cfg.
// The presence of the "network" key switches the container into the non-DPDK mode
// (plain Linux interfaces), which is the only mode that works with Docker veth interfaces.
type valuesCfg struct {
	Network networkCfg `json:"network"`
	System  systemCfg  `json:"system"`
}

type networkCfg struct {
	Interfaces []ifaceCfg `json:"interfaces"`
}

type ifaceCfg struct {
	Name string `json:"name"`
}

type systemCfg struct {
	Hostname             string   `json:"hostname,omitempty"`
	ManagementInterface  *mgmtCfg `json:"managementInterface,omitempty"`
	BaseMacAddress       string   `json:"baseMacAddress,omitempty"`
	MDA                  []mdaCfg `json:"mda,omitempty"`
	DeploymentModel      string   `json:"deploymentModel,omitempty"`
	EmulatedSystemSecret string   `json:"emulatedSystemSecret,omitempty"`
}

type mgmtCfg struct {
	Name        string `json:"name"`
	IPAddressV4 string `json:"ipAddressV4,omitempty"`
	StaticRoute string `json:"staticRoute,omitempty"`
	NextHop     string `json:"nextHop,omitempty"`
}

type mdaCfg struct {
	Type string `json:"type"`
}

// valuesParams are the inputs for the generation of values.cfg.
type valuesParams struct {
	Hostname   string
	MgmtIPv4   string // address with prefix length, e.g. 10.0.1.53/24
	MgmtGw     string // optional, next hop of the default route in the mgmt instance
	DataIfaces []string
	MDAs       []string
	Model      string
	Secret     string
	BaseMAC    string
}

// buildValues renders the values.cfg for the given parameters.
func buildValues(p valuesParams) ([]byte, error) {
	if p.MgmtIPv4 == "" {
		return nil, fmt.Errorf("a management IPv4 address is required")
	}

	if !slices.Contains(validDeploymentModels, p.Model) {
		return nil, fmt.Errorf("invalid deployment model %q, valid values are %q",
			p.Model, validDeploymentModels[1:])
	}

	if p.Secret != "" && !secretRegexp.MatchString(p.Secret) {
		return nil, errors.New("invalid emulated system secret: must be 12-128 characters out " +
			"of a-z A-Z 0-9 !@#$%^&*")
	}

	if err := checkMDAs(p.MDAs); err != nil {
		return nil, err
	}

	// the number of data interfaces can not exceed the number of ports of the m20-v MDAs
	var ports int
	for _, m := range p.MDAs {
		if m == "m20-v" {
			ports += portsPerM20v
		}
	}
	if len(p.DataIfaces) > ports {
		return nil, fmt.Errorf("%d data interfaces requested but the configured MDAs provide "+
			"only %d ports", len(p.DataIfaces), ports)
	}

	v := valuesCfg{
		Network: networkCfg{Interfaces: make([]ifaceCfg, 0, len(p.DataIfaces))},
		System: systemCfg{
			Hostname: p.Hostname,
			// Docker (and so containerlab) can not name container interfaces; the management
			// interface is always eth0.
			ManagementInterface:  &mgmtCfg{Name: "eth0", IPAddressV4: p.MgmtIPv4},
			BaseMacAddress:       p.BaseMAC,
			DeploymentModel:      p.Model,
			EmulatedSystemSecret: p.Secret,
		},
	}

	if p.MgmtGw != "" {
		v.System.ManagementInterface.StaticRoute = "0.0.0.0/0"
		v.System.ManagementInterface.NextHop = p.MgmtGw
	}

	for _, n := range p.DataIfaces {
		v.Network.Interfaces = append(v.Network.Interfaces, ifaceCfg{Name: n})
	}

	for _, m := range p.MDAs {
		v.System.MDA = append(v.System.MDA, mdaCfg{Type: m})
	}

	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return nil, err
	}

	return append(b, '\n'), nil
}

// parseMDAs splits a comma separated list of MDA types.
func parseMDAs(s string) []string {
	var mdas []string

	for _, m := range strings.Split(s, ",") {
		if m = strings.TrimSpace(m); m != "" {
			mdas = append(mdas, m)
		}
	}

	return mdas
}

// checkMDAs validates the MDA list against the VSR-I limits: 4 MDA slots, at most 4 m20-v and
// at most one of each ISA type.
func checkMDAs(mdas []string) error {
	if len(mdas) == 0 {
		return fmt.Errorf("at least one MDA is required")
	}

	if len(mdas) > maxMDAs {
		return fmt.Errorf("a maximum of %d MDAs may be configured, got %d", maxMDAs, len(mdas))
	}

	seen := map[string]int{}

	for _, m := range mdas {
		if !slices.Contains(validMDAs, m) {
			return fmt.Errorf("invalid MDA type %q, valid types are %q", m, validMDAs)
		}

		seen[m]++
	}

	for m, c := range seen {
		if m == "m20-v" && c > maxM20vMDAs {
			return fmt.Errorf("a maximum of %d m20-v MDAs is supported", maxM20vMDAs)
		}

		if m != "m20-v" && c > 1 {
			return fmt.Errorf("a maximum of one %s MDA is supported", m)
		}
	}

	return nil
}

// dataInterfaces validates the endpoint names of a node and returns them ordered by index.
// The cVSR attaches the interfaces listed in values.cfg to its ports in order, so the
// interfaces are expected to be eth1..ethN without gaps.
func dataInterfaces(names []string) ([]string, error) {
	type iface struct {
		idx  int
		name string
	}

	ifaces := make([]iface, 0, len(names))

	for _, n := range names {
		m := dataIfaceRegexp.FindStringSubmatch(n)
		if m == nil {
			return nil, fmt.Errorf("interface %q is not valid, use eth1..eth%d",
				n, maxM20vMDAs*portsPerM20v)
		}

		idx, _ := strconv.Atoi(m[1])
		if idx < 1 || idx > maxM20vMDAs*portsPerM20v {
			return nil, fmt.Errorf("interface %q is out of range, use eth1..eth%d",
				n, maxM20vMDAs*portsPerM20v)
		}

		ifaces = append(ifaces, iface{idx: idx, name: n})
	}

	sort.Slice(ifaces, func(i, j int) bool { return ifaces[i].idx < ifaces[j].idx })

	out := make([]string, 0, len(ifaces))

	for i, f := range ifaces {
		if f.idx != i+1 {
			return nil, fmt.Errorf("interfaces must be contiguous starting at eth1, "+
				"but eth%d is missing", i+1)
		}

		out = append(out, f.name)
	}

	return out, nil
}

// deriveIdentity returns a stable per-node emulated system secret and base MAC address, so that
// nodes of different labs do not share the same values.
func deriveIdentity(seed string) (secret, mac string) {
	h := sha256.Sum256([]byte(seed))

	secret = fmt.Sprintf("%x", h[:16]) // 32 hex characters
	mac = fmt.Sprintf("fa:ac:ff:%02x:%02x:00", h[16], h[17])

	return secret, mac
}

// portAliasToIndex maps an SR OS port name (1/<mda>/<port>) to the index of the Linux interface
// (ethN) that is attached to this port. The cVSR attaches the interfaces eth1..ethN in order to
// the ports of the m20-v MDAs, so the index is the number of ports of the m20-v MDAs in front of
// the given MDA plus the port number. The MDA slot is the position in the list of MDAs.
func portAliasToIndex(mdas []string, name string) (int, error) {
	m := portAliasRegexp.FindStringSubmatch(name)
	if m == nil {
		return 0, fmt.Errorf("%q is not a port name of the form 1/<mda>/<port>", name)
	}

	slot, _ := strconv.Atoi(m[1])
	mda, _ := strconv.Atoi(m[2])
	port, _ := strconv.Atoi(m[3])

	if slot != 1 {
		return 0, fmt.Errorf("port %q: the cVSR has a single card, use card 1", name)
	}

	if mda < 1 || mda > len(mdas) {
		return 0, fmt.Errorf("port %q: MDA %d is not configured, the node has the MDAs %q",
			name, mda, mdas)
	}

	if mdas[mda-1] != "m20-v" {
		return 0, fmt.Errorf("port %q: MDA %d is of type %s which has no ports", name, mda,
			mdas[mda-1])
	}

	if port < 1 || port > portsPerM20v {
		return 0, fmt.Errorf("port %q: m20-v MDAs have the ports 1..%d", name, portsPerM20v)
	}

	idx := port

	for _, t := range mdas[:mda-1] {
		if t == "m20-v" {
			idx += portsPerM20v
		}
	}

	return idx, nil
}
