// Copyright 2026 Nokia
// Licensed under the BSD 3-Clause License.
// SPDX-License-Identifier: BSD-3-Clause

package sros

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func TestBuildValues(t *testing.T) {
	base := vsrValuesParams{
		Hostname:   "cvsr1",
		MgmtIPv4:   "10.0.1.53/24",
		MgmtGw:     "10.0.1.1",
		DataIfaces: []string{"eth1", "eth2"},
		MDAs:       []string{"m20-v", "isa-tunnel-v"},
		Model:      "high-packet-touch",
		Secret:     "123456789012",
		BaseMAC:    "fa:ac:ff:ff:10:00",
	}

	b, err := buildVSRValues(base)
	if err != nil {
		t.Fatal(err)
	}

	var got vsrValuesCfg
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatalf("output is not valid JSON: %v\n%s", err, b)
	}

	want := vsrValuesCfg{
		Network: vsrNetworkCfg{Interfaces: []vsrIfaceCfg{{Name: "eth1"}, {Name: "eth2"}}},
		System: vsrSystemCfg{
			Hostname: "cvsr1",
			ManagementInterface: &vsrMgmtCfg{
				Name: "eth0", IPAddressV4: "10.0.1.53/24",
				StaticRoute: "0.0.0.0/0", NextHop: "10.0.1.1",
			},
			BaseMacAddress:       "fa:ac:ff:ff:10:00",
			MDA:                  []vsrMDACfg{{Type: "m20-v"}, {Type: "isa-tunnel-v"}},
			DeploymentModel:      "high-packet-touch",
			EmulatedSystemSecret: "123456789012",
		},
	}

	if !reflect.DeepEqual(got, want) {
		t.Errorf("unexpected values.cfg\n got: %+v\nwant: %+v", got, want)
	}
}

// The entrypoint switches to DPDK mode when the "network" key is missing or empty, which does not
// work with veth interfaces; it must be present even when the node has no data links.
func TestBuildValuesNetworkKeyAlwaysPresent(t *testing.T) {
	b, err := buildVSRValues(vsrValuesParams{
		Hostname: "n", MgmtIPv4: "10.0.0.2/24", MDAs: []string{"m20-v"},
	})
	if err != nil {
		t.Fatal(err)
	}

	if !strings.Contains(string(b), `"interfaces": []`) {
		t.Errorf("expected an explicit empty interface list, got:\n%s", b)
	}
}

func TestBuildValuesNoGatewayOmitsRoute(t *testing.T) {
	b, err := buildVSRValues(vsrValuesParams{
		Hostname: "n", MgmtIPv4: "10.0.0.2/24", MDAs: []string{"m20-v"},
	})
	if err != nil {
		t.Fatal(err)
	}

	if strings.Contains(string(b), "staticRoute") || strings.Contains(string(b), "nextHop") {
		t.Errorf("did not expect a static route without a gateway:\n%s", b)
	}
}

func TestBuildValuesErrors(t *testing.T) {
	ok := vsrValuesParams{Hostname: "n", MgmtIPv4: "10.0.0.2/24", MDAs: []string{"m20-v"}}

	tests := map[string]func(p *vsrValuesParams){
		"no mgmt address":  func(p *vsrValuesParams) { p.MgmtIPv4 = "" },
		"bad model":        func(p *vsrValuesParams) { p.Model = "turbo" },
		"short secret":     func(p *vsrValuesParams) { p.Secret = "short" },
		"comma in secret":  func(p *vsrValuesParams) { p.Secret = "aaaaaaaaaaaa,b" },
		"no mdas":          func(p *vsrValuesParams) { p.MDAs = nil },
		"unknown mda":      func(p *vsrValuesParams) { p.MDAs = []string{"m20-x"} },
		"five mdas":        func(p *vsrValuesParams) { p.MDAs = []string{"m20-v", "m20-v", "m20-v", "m20-v", "isa-aa-v"} },
		"duplicate isa":    func(p *vsrValuesParams) { p.MDAs = []string{"m20-v", "isa-aa-v", "isa-aa-v"} },
		"more ifaces than": func(p *vsrValuesParams) { p.DataIfaces = make([]string, 21) },
	}

	for name, mutate := range tests {
		t.Run(name, func(t *testing.T) {
			p := ok
			mutate(&p)

			if _, err := buildVSRValues(p); err == nil {
				t.Errorf("expected an error")
			}
		})
	}
}

func TestBuildValuesPortsGrowWithMDAs(t *testing.T) {
	p := vsrValuesParams{
		Hostname: "n", MgmtIPv4: "10.0.0.2/24",
		MDAs:       []string{"m20-v", "m20-v"},
		DataIfaces: make([]string, 40),
	}

	if _, err := buildVSRValues(p); err != nil {
		t.Errorf("40 interfaces should fit two m20-v MDAs: %v", err)
	}
}

func TestParseMDAs(t *testing.T) {
	got := parseVSRMDAs(" m20-v, isa-tunnel-v ,,")
	want := []string{"m20-v", "isa-tunnel-v"}

	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestDataInterfaces(t *testing.T) {
	got, err := vsrDataInterfaces([]string{"eth3", "eth1", "eth2"})
	if err != nil {
		t.Fatal(err)
	}

	if want := []string{"eth1", "eth2", "eth3"}; !reflect.DeepEqual(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}

	if got, err := vsrDataInterfaces(nil); err != nil || len(got) != 0 {
		t.Errorf("no interfaces should be fine, got %q, %v", got, err)
	}

	for _, bad := range [][]string{
		{"eth0"}, {"e1-1-1"}, {"eth81"}, {"eth1", "eth3"}, {"mgmt"},
	} {
		if _, err := vsrDataInterfaces(bad); err == nil {
			t.Errorf("expected an error for %q", bad)
		}
	}
}

func TestDeriveIdentity(t *testing.T) {
	s1, m1 := vsrDeriveIdentity("clab-lab-n1")
	s2, m2 := vsrDeriveIdentity("clab-lab-n1")
	s3, m3 := vsrDeriveIdentity("clab-lab-n2")

	if s1 != s2 || m1 != m2 {
		t.Error("identity must be stable for the same node")
	}

	if s1 == s3 || m1 == m3 {
		t.Error("identity must differ between nodes")
	}

	if !vsrSecretRegexp.MatchString(s1) {
		t.Errorf("derived secret %q is not valid", s1)
	}

	if !strings.HasPrefix(m1, "fa:ac:ff:") || !strings.HasSuffix(m1, ":00") {
		t.Errorf("unexpected MAC %q", m1)
	}
}

func TestPortAliasToIndex(t *testing.T) {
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
		{"isa has no ports", []string{"m20-v", "isa-tunnel-v"}, "1/2/1", 0, true},
		{"mda not configured", []string{"m20-v"}, "1/2/1", 0, true},
		{"port too high", []string{"m20-v"}, "1/1/21", 0, true},
		{"port zero", []string{"m20-v"}, "1/1/0", 0, true},
		{"other card", []string{"m20-v"}, "2/1/1", 0, true},
		{"breakout not supported", []string{"m20-v"}, "1/1/c1/1", 0, true},
		{"ethX is not an alias", []string{"m20-v"}, "eth1", 0, true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := vsrPortToIndex(tt.mdas, tt.port)
			if (err != nil) != tt.err {
				t.Fatalf("err = %v, want error: %v", err, tt.err)
			}

			if got != tt.want {
				t.Fatalf("got %d, want %d", got, tt.want)
			}
		})
	}
}
