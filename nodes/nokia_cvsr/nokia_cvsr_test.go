// Copyright 2026 Nokia
// Licensed under the BSD 3-Clause License.
// SPDX-License-Identifier: BSD-3-Clause

package nokia_cvsr

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	clablinks "github.com/srl-labs/containerlab/links"
	clabnodes "github.com/srl-labs/containerlab/nodes"
	clabtypes "github.com/srl-labs/containerlab/types"
)

// fakeEndpoint only provides the interface name, which is all the node looks at.
type fakeEndpoint struct {
	clablinks.Endpoint
	name string
}

func (f fakeEndpoint) GetIfaceName() string { return f.name }

func newTestNode(t *testing.T, cfg *clabtypes.NodeConfig, ifaces ...string) *nokiaCvsr {
	t.Helper()

	n := new(nokiaCvsr)
	if err := n.Init(cfg); err != nil {
		t.Fatal(err)
	}

	n.WithMgmtNet(&clabtypes.MgmtNet{IPv4Subnet: "10.0.1.0/24", IPv4Gw: "10.0.1.1"})

	for _, i := range ifaces {
		n.Endpoints = append(n.Endpoints, fakeEndpoint{name: i})
	}

	return n
}

func write(t *testing.T, p, content string) string {
	t.Helper()

	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}

	return p
}

func TestInitDefaults(t *testing.T) {
	n := newTestNode(t, &clabtypes.NodeConfig{ShortName: "cvsr1"})

	if n.Cfg.Memory != defaultMemory {
		t.Errorf("memory default: got %q, want %q", n.Cfg.Memory, defaultMemory)
	}

	if n.LicensePolicy != clabtypes.LicensePolicyRequired {
		t.Errorf("a license must be required")
	}

	// an explicit memory limit must be kept
	n = newTestNode(t, &clabtypes.NodeConfig{ShortName: "cvsr1", Memory: "8gb"})
	if n.Cfg.Memory != "8gb" {
		t.Errorf("explicit memory was overridden: %q", n.Cfg.Memory)
	}
}

func TestPreDeploy(t *testing.T) {
	tmp := t.TempDir()
	lic := write(t, filepath.Join(tmp, "lic.txt"), "LICENSE")
	startup := write(t, filepath.Join(tmp, "startup.cfg"), "configure {}\n")
	labDir := filepath.Join(tmp, "clab-x", "cvsr1")

	n := newTestNode(t, &clabtypes.NodeConfig{
		ShortName:       "cvsr1",
		LongName:        "clab-x-cvsr1",
		LabDir:          labDir,
		License:         lic,
		StartupConfig:   startup,
		MgmtIPv4Address: "10.0.1.53",
		Env:             map[string]string{envMDA: "m20-v,isa-tunnel-v", envDeploymentModel: "high-packet-touch"},
	}, "eth2", "eth1")

	if err := n.PreDeploy(context.Background(), &clabnodes.PreDeployParams{}); err != nil {
		t.Fatal(err)
	}

	// license and startup config land on cf3
	for p, want := range map[string]string{
		"cf3/license.txt": "LICENSE",
		"cf3/config.cfg":  "configure {}\n",
	} {
		b, err := os.ReadFile(filepath.Join(labDir, p))
		if err != nil || string(b) != want {
			t.Errorf("%s: got %q, %v; want %q", p, b, err, want)
		}
	}

	// values.cfg is rendered from the node
	b, err := os.ReadFile(filepath.Join(labDir, "config", "values.cfg"))
	if err != nil {
		t.Fatal(err)
	}

	for _, s := range []string{
		`"name": "eth0"`, `"ipAddressV4": "10.0.1.53/24"`, `"nextHop": "10.0.1.1"`,
		`"hostname": "cvsr1"`, `"deploymentModel": "high-packet-touch"`,
		`"type": "isa-tunnel-v"`,
	} {
		if !strings.Contains(string(b), s) {
			t.Errorf("values.cfg is missing %s:\n%s", s, b)
		}
	}

	// interfaces are listed in order, whatever the order of the links
	if i1, i2 := strings.Index(string(b), `"eth1"`), strings.Index(string(b), `"eth2"`); i1 < 0 || i2 < i1 {
		t.Errorf("interfaces are not ordered:\n%s", b)
	}

	if len(n.Cfg.Binds) != 4 {
		t.Fatalf("expected 4 binds, got %v", n.Cfg.Binds)
	}

	for _, dst := range []string{valuesCfgDst, cf1Dst, cf2Dst, cf3Dst} {
		var found bool

		for _, b := range n.Cfg.Binds {
			found = found || strings.HasSuffix(b, ":"+dst)
		}

		if !found {
			t.Errorf("no bind for %s in %v", dst, n.Cfg.Binds)
		}
	}
}

func TestPreDeployKeepsSavedConfig(t *testing.T) {
	tmp := t.TempDir()
	lic := write(t, filepath.Join(tmp, "lic.txt"), "L")
	startup := write(t, filepath.Join(tmp, "startup.cfg"), "from-topology")
	labDir := filepath.Join(tmp, "n")

	if err := os.MkdirAll(filepath.Join(labDir, "cf3"), 0o755); err != nil {
		t.Fatal(err)
	}

	saved := write(t, filepath.Join(labDir, "cf3", "config.cfg"), "saved-on-node")

	cfg := func(enforce bool) *clabtypes.NodeConfig {
		return &clabtypes.NodeConfig{
			ShortName: "n", LongName: "n", LabDir: labDir, License: lic,
			StartupConfig: startup, EnforceStartupConfig: enforce, MgmtIPv4Address: "10.0.1.2",
		}
	}

	if err := newTestNode(t, cfg(false)).PreDeploy(context.Background(),
		&clabnodes.PreDeployParams{}); err != nil {
		t.Fatal(err)
	}

	if b, _ := os.ReadFile(saved); string(b) != "saved-on-node" {
		t.Errorf("saved config was overwritten: %q", b)
	}

	if err := newTestNode(t, cfg(true)).PreDeploy(context.Background(),
		&clabnodes.PreDeployParams{}); err != nil {
		t.Fatal(err)
	}

	if b, _ := os.ReadFile(saved); string(b) != "from-topology" {
		t.Errorf("enforce-startup-config did not replace the config: %q", b)
	}
}

func TestPreDeployRequiresStaticMgmtAddress(t *testing.T) {
	n := newTestNode(t, &clabtypes.NodeConfig{ShortName: "n", LabDir: t.TempDir()})

	err := n.PreDeploy(context.Background(), &clabnodes.PreDeployParams{})
	if err == nil || !strings.Contains(err.Error(), "mgmt-ipv4") {
		t.Errorf("expected an error pointing at mgmt-ipv4, got %v", err)
	}
}

func TestCheckInterfaceName(t *testing.T) {
	cfg := func() *clabtypes.NodeConfig { return &clabtypes.NodeConfig{ShortName: "n"} }

	if err := newTestNode(t, cfg(), "eth1", "eth2").CheckInterfaceName(); err != nil {
		t.Errorf("valid names rejected: %v", err)
	}

	for _, bad := range [][]string{{"eth0"}, {"e1-1-1"}, {"eth1", "eth3"}} {
		if err := newTestNode(t, cfg(), bad...).CheckInterfaceName(); err == nil {
			t.Errorf("expected an error for %q", bad)
		}
	}
}

func TestKindRegistered(t *testing.T) {
	r := clabnodes.NewNodeRegistry()
	Register(r)

	node, err := r.NewNodeOfKind("nokia_cvsr")
	if err != nil {
		t.Fatal(err)
	}

	if _, ok := node.(*nokiaCvsr); !ok {
		t.Errorf("unexpected node type %T", node)
	}

	attrs := r.GetGenerateNodeAttributes()["nokia_cvsr"]
	if attrs == nil || !attrs.IsGenerateable() || attrs.GetInterfaceFormat() != "eth%d" {
		t.Errorf("unexpected generate attributes: %+v", attrs)
	}
}

func TestAddEndpointMapsPortNames(t *testing.T) {
	n := newTestNode(t, &clabtypes.NodeConfig{
		ShortName: "c1",
		Env:       map[string]string{envMDA: "m20-v,m20-v,isa-tunnel-v"},
	})

	var eps []clablinks.Endpoint

	for _, name := range []string{"1/1/1", "eth2", "1/2/1"} {
		ep := clablinks.NewEndpointVeth(clablinks.NewEndpointGeneric(n, name, nil))
		eps = append(eps, ep)

		if err := n.AddEndpoint(ep); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}

	want := []struct{ name, alias string }{{"eth1", "1/1/1"}, {"eth2", ""}, {"eth21", "1/2/1"}}
	for i, w := range want {
		if eps[i].GetIfaceName() != w.name || eps[i].GetIfaceAlias() != w.alias {
			t.Errorf("endpoint %d: got %q (alias %q), want %q (alias %q)", i,
				eps[i].GetIfaceName(), eps[i].GetIfaceAlias(), w.name, w.alias)
		}
	}

	// MDA 3 is an ISA and has no ports
	bad := clablinks.NewEndpointVeth(clablinks.NewEndpointGeneric(n, "1/3/1", nil))
	if err := n.AddEndpoint(bad); err == nil {
		t.Error("expected an error for a port of an ISA MDA")
	}
}
