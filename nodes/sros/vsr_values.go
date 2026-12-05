// Copyright 2026 Nokia
// Licensed under the BSD 3-Clause License.
// SPDX-License-Identifier: BSD-3-Clause

package sros

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
)

const (
	// vsrMaxMDAs is the number of MDA slots (1..4) of the virtual IOM of a VSR-I.
	vsrMaxMDAs = 4
	// vsrPortsPerM20v is the number of ports of one m20-v MDA.
	vsrPortsPerM20v = 20
	// vsrMaxDataIfaces is the number of ports of four m20-v MDAs.
	vsrMaxDataIfaces = vsrMaxMDAs * vsrPortsPerM20v

	vsrMDAm20v = "m20-v"
	vsrMDANone = "none"
	// vsrMDAisaMS is the equipped type of every ISA MDA, it can't be provisioned.
	vsrMDAisaMS = "isa-ms-v"
)

var (
	// MDA types the cVSR container image accepts (see /opt/nokia/entrypoint). The image boots
	// every ISA type as isa-ms-v; "none" leaves the slot empty.
	vsrValidMDAs = []string{
		vsrMDAm20v, "isa-aa-v", "isa-bb-v", "isa-tunnel-v", "isa-ms-v", vsrMDANone,
	}

	vsrValidDeploymentModels = []string{"", "high-packet-touch", "queue-scale", "route-reflector"}

	// the emulated system secret is a 12..128 character string of a restricted charset.
	vsrSecretRegexp = regexp.MustCompile(`^[A-Za-z0-9!@#$%^&*]{12,128}$`)

	vsrDataIfaceRegexp = regexp.MustCompile(`^eth(\d+)$`)

	// vsrPortRegexp matches SR OS port names of the integrated VSR-I: <card>/<mda>/<port>.
	vsrPortRegexp = regexp.MustCompile(`^(?P<card>\d+)/(?P<mda>\d+)/(?P<port>\d+)$`)
)

// vsrValuesCfg is the JSON document the cVSR entrypoint reads from /nokia/config/values.cfg.
// The presence of the "network" key switches the container into the non-DPDK mode
// (plain Linux interfaces), which is the only mode that works with veth interfaces.
type vsrValuesCfg struct {
	Network vsrNetworkCfg `json:"network"`
	System  vsrSystemCfg  `json:"system"`
	Worker  *vsrWorkerCfg `json:"worker,omitempty"`
}

// vsrWorkerCfg carries the CPU count of the node. The entrypoint needs it to apply controlCores.
type vsrWorkerCfg struct {
	Resources vsrResourcesCfg `json:"resources"`
}

type vsrResourcesCfg struct {
	CPU int `json:"cpu"`
}

type vsrCPUsCfg struct {
	ControlCores    int `json:"controlCores,omitempty"`
	DispatcherCores int `json:"dispatcherCores,omitempty"`
}

type vsrNetworkCfg struct {
	Interfaces []vsrIfaceCfg `json:"interfaces"`
}

type vsrIfaceCfg struct {
	Name string `json:"name"`
}

type vsrDNSCfg struct {
	Primary   string `json:"primary,omitempty"`
	Secondary string `json:"secondary,omitempty"`
	Domain    string `json:"domain,omitempty"`
}

type vsrSystemCfg struct {
	DNS                  *vsrDNSCfg  `json:"dns,omitempty"`
	Hostname             string      `json:"hostname,omitempty"`
	ManagementInterface  *vsrMgmtCfg `json:"managementInterface,omitempty"`
	BaseMacAddress       string      `json:"baseMacAddress,omitempty"`
	MDA                  []vsrMDACfg `json:"mda,omitempty"`
	DeploymentModel      string      `json:"deploymentModel,omitempty"`
	EmulatedSystemSecret string      `json:"emulatedSystemSecret,omitempty"`
	CPUs                 *vsrCPUsCfg `json:"cpus,omitempty"`
}

type vsrMgmtCfg struct {
	Name        string `json:"name"`
	IPAddressV4 string `json:"ipAddressV4,omitempty"`
	IPAddressV6 string `json:"ipAddressV6,omitempty"`
	StaticRoute string `json:"staticRoute,omitempty"`
	NextHop     string `json:"nextHop,omitempty"`
}

type vsrMDACfg struct {
	Type string `json:"type"`
}

// vsrValuesParams are the inputs for the generation of values.cfg.
type vsrValuesParams struct {
	Hostname     string
	MgmtIPv4     string // address with prefix length, e.g. 10.0.1.53/24
	MgmtIPv6     string // optional, address with prefix length
	MgmtGw       string // optional, IPv4 next hop of the default route in the mgmt instance
	DNSPrimary   string
	DNSSecondary string
	DNSDomain    string
	DataIfaces   []string // eth1..ethN in port order, see vsrDataInterfaces
	MDAs         []string
	Model        string
	Secret       string
	BaseMAC      string
	// CPUs is the size of the cpu-set; 0 leaves the worker resources out of values.cfg.
	CPUs            int
	ControlCores    int // 0 leaves the control cores to the cVSR
	DispatcherCores int // 0 or 1
}

// buildVSRValues renders the values.cfg for the given parameters.
func buildVSRValues(p vsrValuesParams) ([]byte, error) {
	if p.MgmtIPv4 == "" {
		return nil, fmt.Errorf("a management IPv4 address is required")
	}

	if !slices.Contains(vsrValidDeploymentModels, p.Model) {
		return nil, fmt.Errorf("invalid deployment model %q, valid values are %q",
			p.Model, vsrValidDeploymentModels[1:])
	}

	if p.Secret != "" && !vsrSecretRegexp.MatchString(p.Secret) {
		return nil, errors.New("invalid emulated system secret: must be 12-128 characters out " +
			"of a-z A-Z 0-9 !@#$%^&*")
	}

	if err := checkVSRMDAs(p.MDAs); err != nil {
		return nil, err
	}

	if ports := vsrPorts(p.MDAs); len(p.DataIfaces) > ports {
		return nil, fmt.Errorf("%d data interfaces requested but the configured MDAs provide "+
			"only %d ports", len(p.DataIfaces), ports)
	}

	v := vsrValuesCfg{
		Network: vsrNetworkCfg{Interfaces: make([]vsrIfaceCfg, 0, len(p.DataIfaces))},
		System: vsrSystemCfg{
			Hostname: p.Hostname,
			// the container runtime can not name container interfaces; the management
			// interface is always eth0.
			ManagementInterface: &vsrMgmtCfg{
				Name:        "eth0",
				IPAddressV4: p.MgmtIPv4,
				IPAddressV6: p.MgmtIPv6,
			},
			BaseMacAddress:       p.BaseMAC,
			DeploymentModel:      p.Model,
			EmulatedSystemSecret: p.Secret,
		},
	}

	if p.DNSPrimary != "" {
		v.System.DNS = &vsrDNSCfg{
			Primary:   p.DNSPrimary,
			Secondary: p.DNSSecondary,
			Domain:    p.DNSDomain,
		}
	}

	if p.MgmtGw != "" {
		v.System.ManagementInterface.StaticRoute = "0.0.0.0/0"
		v.System.ManagementInterface.NextHop = p.MgmtGw
	}

	if p.CPUs > 0 {
		v.Worker = &vsrWorkerCfg{Resources: vsrResourcesCfg{CPU: p.CPUs}}
	}

	if p.ControlCores > 0 || p.DispatcherCores > 0 {
		v.System.CPUs = &vsrCPUsCfg{
			ControlCores:    p.ControlCores,
			DispatcherCores: p.DispatcherCores,
		}
	}

	for _, n := range p.DataIfaces {
		v.Network.Interfaces = append(v.Network.Interfaces, vsrIfaceCfg{Name: n})
	}

	for _, m := range p.MDAs {
		v.System.MDA = append(v.System.MDA, vsrMDACfg{Type: m})
	}

	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return nil, err
	}

	return append(b, '\n'), nil
}

// checkVSRMDAs validates the MDA list (index i is MDA slot i+1) against the VSR-I limits:
// 4 MDA slots and at most one of each ISA type.
func checkVSRMDAs(mdas []string) error {
	if len(mdas) == 0 {
		return fmt.Errorf("at least one MDA is required")
	}

	if len(mdas) > vsrMaxMDAs {
		return fmt.Errorf("a maximum of %d MDAs may be configured, got %d", vsrMaxMDAs, len(mdas))
	}

	seen := map[string]int{}

	for _, m := range mdas {
		if !slices.Contains(vsrValidMDAs, m) {
			return fmt.Errorf("invalid MDA type %q, valid types are %q", m, vsrValidMDAs)
		}

		seen[m]++
	}

	for m, c := range seen {
		if m != vsrMDAm20v && m != vsrMDANone && c > 1 {
			return fmt.Errorf("a maximum of one %s MDA is supported", m)
		}
	}

	return nil
}

// vsrPorts returns the number of data ports of the MDAs; only m20-v MDAs have ports.
func vsrPorts(mdas []string) int {
	var ports int

	for _, m := range mdas {
		if m == vsrMDAm20v {
			ports += vsrPortsPerM20v
		}
	}

	return ports
}

// vsrDataInterfaces validates the endpoint names of a node and returns the interfaces for
// values.cfg. The cVSR attaches the listed interfaces to its ports in order, so the ports of a
// node must be contiguous from eth1: every interface up to the highest linked one must be linked.
func vsrDataInterfaces(names []string) ([]string, error) {
	linked := map[int]bool{}
	highest := 0

	for _, n := range names {
		m := vsrDataIfaceRegexp.FindStringSubmatch(n)
		if m == nil {
			return nil, fmt.Errorf("interface %q is not valid, use eth1..eth%d",
				n, vsrMaxDataIfaces)
		}

		idx, _ := strconv.Atoi(m[1])
		if idx < 1 || idx > vsrMaxDataIfaces {
			return nil, fmt.Errorf("interface %q is out of range, use eth1..eth%d",
				n, vsrMaxDataIfaces)
		}

		linked[idx] = true
		highest = max(highest, idx)
	}

	var ifaces []string
	for i := 1; i <= highest; i++ {
		if !linked[i] {
			return nil, fmt.Errorf("interface eth%d is not linked, the ports of a node must be "+
				"contiguous from eth1", i)
		}
		ifaces = append(ifaces, fmt.Sprintf("eth%d", i))
	}

	return ifaces, nil
}

// vsrDeriveIdentity returns a stable per-node emulated system secret and base MAC address, so that
// nodes of different labs do not share the same values.
func vsrDeriveIdentity(seed string) (secret, mac string) {
	h := sha256.Sum256([]byte(seed))

	secret = fmt.Sprintf("%x", h[:16]) // 32 hex characters
	mac = fmt.Sprintf("fa:ac:ff:%02x:%02x:00", h[16], h[17])

	return secret, mac
}

// vsrPortToIndex maps an SR OS port name (1/<mda>/<port>) to the index of the Linux interface
// (ethN) that is attached to this port. The cVSR attaches the interfaces eth1..ethN in order to
// the ports of the m20-v MDAs, so the index is the number of ports of the m20-v MDAs in front of
// the given MDA plus the port number. The MDA slot is the position in the list of MDAs.
func vsrPortToIndex(mdas []string, name string) (int, error) {
	m := vsrPortRegexp.FindStringSubmatch(name)
	if m == nil {
		return 0, fmt.Errorf("%q is not a port name of the form 1/<mda>/<port>", name)
	}

	card, _ := strconv.Atoi(m[1])
	mda, _ := strconv.Atoi(m[2])
	port, _ := strconv.Atoi(m[3])

	if card != 1 {
		return 0, fmt.Errorf("port %q: the cVSR has a single card, use card 1", name)
	}

	if mda < 1 || mda > len(mdas) || mdas[mda-1] == vsrMDANone {
		return 0, fmt.Errorf("port %q: MDA %d is not configured, the node has the MDAs %q",
			name, mda, mdas)
	}

	if mdas[mda-1] != vsrMDAm20v {
		return 0, fmt.Errorf("port %q: MDA %d is of type %s which has no ports", name, mda,
			mdas[mda-1])
	}

	if port < 1 || port > vsrPortsPerM20v {
		return 0, fmt.Errorf("port %q: m20-v MDAs have the ports 1..%d", name, vsrPortsPerM20v)
	}

	return vsrPorts(mdas[:mda-1]) + port, nil
}
