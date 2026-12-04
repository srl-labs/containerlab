// Copyright 2026 Nokia
// Licensed under the BSD 3-Clause License.
// SPDX-License-Identifier: BSD-3-Clause

package sros

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBuildVSRValues(t *testing.T) {
	b, err := buildVSRValues(vsrValuesParams{
		Hostname:     "cvsr1",
		MgmtIPv4:     "10.0.1.53/24",
		MgmtIPv6:     "3fff::53/64",
		MgmtGw:       "10.0.1.1",
		DNSPrimary:   "10.0.0.1",
		DNSSecondary: "10.0.0.2",
		DNSDomain:    "lab.example",
		DataIfaces:   []string{"eth1", "eth2"},
		MDAs:         []string{"m20-v", "isa-tunnel-v"},
		Model:        "high-packet-touch",
		Secret:       "123456789012",
		BaseMAC:      "fa:ac:ff:ff:10:00",
	})
	require.NoError(t, err)

	var got vsrValuesCfg
	require.NoError(t, json.Unmarshal(b, &got), string(b))

	assert.Equal(t, vsrValuesCfg{
		Network: vsrNetworkCfg{Interfaces: []vsrIfaceCfg{{Name: "eth1"}, {Name: "eth2"}}},
		System: vsrSystemCfg{
			DNS:      &vsrDNSCfg{Primary: "10.0.0.1", Secondary: "10.0.0.2", Domain: "lab.example"},
			Hostname: "cvsr1",
			ManagementInterface: &vsrMgmtCfg{
				Name: "eth0", IPAddressV4: "10.0.1.53/24", IPAddressV6: "3fff::53/64",
				StaticRoute: "0.0.0.0/0", NextHop: "10.0.1.1",
			},
			BaseMacAddress:       "fa:ac:ff:ff:10:00",
			MDA:                  []vsrMDACfg{{Type: "m20-v"}, {Type: "isa-tunnel-v"}},
			DeploymentModel:      "high-packet-touch",
			EmulatedSystemSecret: "123456789012",
		},
	}, got)
}

// The entrypoint switches to DPDK mode when the "network" key is missing, which does not work
// with veth interfaces; it must be present even when the node has no data links.
func TestBuildVSRValuesNetworkKeyAlwaysPresent(t *testing.T) {
	b, err := buildVSRValues(vsrValuesParams{
		Hostname: "n", MgmtIPv4: "10.0.0.2/24", MDAs: []string{"m20-v"},
	})
	require.NoError(t, err)
	assert.Contains(t, string(b), `"interfaces": []`)
}

func TestBuildVSRValuesOptionalKeys(t *testing.T) {
	b, err := buildVSRValues(vsrValuesParams{
		Hostname: "n", MgmtIPv4: "10.0.0.2/24", MDAs: []string{"m20-v"},
	})
	require.NoError(t, err)

	for _, key := range []string{"staticRoute", "nextHop", "ipAddressV6", "dns"} {
		assert.NotContains(t, string(b), key)
	}
}

func TestBuildVSRValuesErrors(t *testing.T) {
	ok := vsrValuesParams{Hostname: "n", MgmtIPv4: "10.0.0.2/24", MDAs: []string{"m20-v"}}

	tests := map[string]func(p *vsrValuesParams){
		"no mgmt address": func(p *vsrValuesParams) { p.MgmtIPv4 = "" },
		"bad model":       func(p *vsrValuesParams) { p.Model = "turbo" },
		"short secret":    func(p *vsrValuesParams) { p.Secret = "short" },
		"comma in secret": func(p *vsrValuesParams) { p.Secret = "aaaaaaaaaaaa,b" },
		"no mdas":         func(p *vsrValuesParams) { p.MDAs = nil },
		"unknown mda":     func(p *vsrValuesParams) { p.MDAs = []string{"m20-x"} },
		"five mdas": func(p *vsrValuesParams) {
			p.MDAs = []string{"m20-v", "m20-v", "m20-v", "m20-v", "isa-aa-v"}
		},
		"duplicate isa": func(p *vsrValuesParams) {
			p.MDAs = []string{"m20-v", "isa-aa-v", "isa-aa-v"}
		},
		"more ifaces than": func(p *vsrValuesParams) { p.DataIfaces = make([]string, 21) },
		"ifaces without m20": func(p *vsrValuesParams) {
			p.MDAs, p.DataIfaces = []string{"none"}, []string{"eth1"}
		},
	}

	for name, mutate := range tests {
		t.Run(name, func(t *testing.T) {
			p := ok
			mutate(&p)

			_, err := buildVSRValues(p)
			assert.Error(t, err)
		})
	}
}

func TestCheckVSRMDAs(t *testing.T) {
	for _, ok := range [][]string{
		{"m20-v"},
		{"m20-v", "m20-v", "m20-v", "m20-v"},
		{"m20-v", "none", "none", "m20-v"},
		{"m20-v", "isa-ms-v", "isa-tunnel-v"},
	} {
		assert.NoError(t, checkVSRMDAs(ok), ok)
	}
}

func TestBuildVSRValuesPortsGrowWithMDAs(t *testing.T) {
	_, err := buildVSRValues(vsrValuesParams{
		Hostname: "n", MgmtIPv4: "10.0.0.2/24",
		MDAs:       []string{"m20-v", "none", "m20-v"},
		DataIfaces: make([]string, 40),
	})
	assert.NoError(t, err, "40 interfaces should fit two m20-v MDAs")
}

func TestVSRDataInterfaces(t *testing.T) {
	tests := []struct {
		names      []string
		ifaces     []string
		gaps       []string
		errContain string
	}{
		{names: nil},
		{names: []string{"eth3", "eth1", "eth2"}, ifaces: []string{"eth1", "eth2", "eth3"}},
		{
			names:  []string{"eth5"},
			ifaces: []string{"eth1", "eth2", "eth3", "eth4", "eth5"},
			gaps:   []string{"eth1", "eth2", "eth3", "eth4"},
		},
		{
			names:  []string{"eth1", "eth3"},
			ifaces: []string{"eth1", "eth2", "eth3"},
			gaps:   []string{"eth2"},
		},
		{names: []string{"eth0"}, errContain: "out of range"},
		{names: []string{"eth81"}, errContain: "out of range"},
		{names: []string{"e1-1-1"}, errContain: "not valid"},
		{names: []string{"mgmt"}, errContain: "not valid"},
	}

	for _, tt := range tests {
		t.Run(strings.Join(tt.names, ","), func(t *testing.T) {
			ifaces, gaps, err := vsrDataInterfaces(tt.names)
			if tt.errContain != "" {
				require.ErrorContains(t, err, tt.errContain)
				return
			}

			require.NoError(t, err)
			assert.Equal(t, tt.ifaces, ifaces)
			assert.Equal(t, tt.gaps, gaps)
		})
	}
}

func TestVSRDeriveIdentity(t *testing.T) {
	s1, m1 := vsrDeriveIdentity("clab-lab-n1")
	s2, m2 := vsrDeriveIdentity("clab-lab-n1")
	s3, m3 := vsrDeriveIdentity("clab-lab-n2")

	assert.Equal(t, s1, s2)
	assert.Equal(t, m1, m2)
	assert.NotEqual(t, s1, s3)
	assert.NotEqual(t, m1, m3)
	assert.Regexp(t, vsrSecretRegexp, s1)
	assert.Regexp(t, `^fa:ac:ff:[0-9a-f]{2}:[0-9a-f]{2}:00$`, m1)
}

func TestVSRPortToIndex(t *testing.T) {
	tests := []struct {
		name string
		mdas []string
		port string
		want int
		err  bool
	}{
		{"first port", []string{"m20-v", "isa-tunnel-v"}, "1/1/1", 1, false},
		{"last port", []string{"m20-v"}, "1/1/20", 20, false},
		{"second m20-v", []string{"m20-v", "m20-v"}, "1/2/3", 23, false},
		{"isa in front is skipped", []string{"isa-tunnel-v", "m20-v"}, "1/2/1", 1, false},
		{"none in front is skipped", []string{"m20-v", "none", "m20-v"}, "1/3/1", 21, false},
		{"isa has no ports", []string{"m20-v", "isa-tunnel-v"}, "1/2/1", 0, true},
		{"none slot", []string{"m20-v", "none", "m20-v"}, "1/2/1", 0, true},
		{"mda not configured", []string{"m20-v"}, "1/2/1", 0, true},
		{"port too high", []string{"m20-v"}, "1/1/21", 0, true},
		{"port zero", []string{"m20-v"}, "1/1/0", 0, true},
		{"other card", []string{"m20-v"}, "2/1/1", 0, true},
		{"breakout not supported", []string{"m20-v"}, "1/1/c1/1", 0, true},
		{"ethX is not a port name", []string{"m20-v"}, "eth1", 0, true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := vsrPortToIndex(tt.mdas, tt.port)
			if tt.err {
				assert.Error(t, err)
				return
			}

			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}
