package core

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	clablinks "github.com/srl-labs/containerlab/links"
	clabmocksmocknodes "github.com/srl-labs/containerlab/mocks/mocknodes"
	clabnodes "github.com/srl-labs/containerlab/nodes"
	clabtypes "github.com/srl-labs/containerlab/types"
	"go.uber.org/mock/gomock"
)

func TestStateStoresPreferredAllocationsSeparatelyFromTopology(t *testing.T) {
	paths := &clabtypes.TopoPaths{}
	if err := paths.SetLabDir(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	cfg := &clabtypes.NodeConfig{
		ShortName:       "node",
		MgmtIPv4Address: "192.0.2.5",
		MgmtIPv6Address: "2001:db8::5",
	}
	ctrl := gomock.NewController(t)
	node := clabmocksmocknodes.NewMockNode(ctrl)
	node.EXPECT().Config().Return(cfg).AnyTimes()
	topology := clabtypes.NewTopology()
	topology.Nodes["node"] = &clabtypes.NodeDefinition{Kind: "linux"}
	c := &CLab{
		TopoPaths: paths,
		Config: &Config{
			Topology: topology,
			Mgmt:     &clabtypes.MgmtNet{IPv4Subnet: "192.0.2.0/24", IPv6Subnet: "2001:db8::/64"},
		},
		Nodes: map[string]clabnodes.Node{"node": node},
	}
	if err := c.WriteState(context.Background()); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(paths.StateFile())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "ipam:\n  node:\n    ipv4: 192.0.2.5\n") {
		t.Fatalf("unexpected state format:\n%s", data)
	}
	state, err := c.LoadState()
	if err != nil {
		t.Fatal(err)
	}
	preferred := state.IPAM["node"]
	if preferred.IPv4 != cfg.MgmtIPv4Address || preferred.IPv6 != cfg.MgmtIPv6Address {
		t.Fatalf("missing preferred allocation: %+v", preferred)
	}
	if state.Topology.Nodes["node"].MgmtIPv4 != "" || topology.Nodes["node"].MgmtIPv4 != "" {
		t.Fatal("allocation preferences changed desired topology")
	}
	// A no-op apply can have unpopulated runtime fields; preserve its prior preferences.
	cfg.MgmtIPv4Address, cfg.MgmtIPv6Address = "", ""
	if err := c.WriteState(context.Background()); err != nil {
		t.Fatal(err)
	}
	state, err = c.LoadState()
	if err != nil {
		t.Fatal(err)
	}
	if state.IPAM["node"].IPv4 != "192.0.2.5" {
		t.Fatal("no-op write lost allocation")
	}
	// Topology changes do not discard the last allocated address.
	topology.Nodes["node"].MgmtIPv4 = "192.0.2.9"
	if err := c.WriteState(context.Background()); err != nil {
		t.Fatal(err)
	}
	state, err = c.LoadState()
	if err != nil {
		t.Fatal(err)
	}
	if state.IPAM["node"].IPv4 != "192.0.2.5" ||
		state.Topology.Nodes["node"].MgmtIPv4 != "192.0.2.9" {
		t.Fatal("topology change discarded preferred allocation")
	}
	entries, err := os.ReadDir(filepath.Dir(paths.StateFile()))
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".tmp") {
			t.Fatal("temporary state file leaked")
		}
	}
	// Deleted nodes must not keep preferences indefinitely.
	delete(c.Nodes, "node")
	if err := c.WriteState(context.Background()); err != nil {
		t.Fatal(err)
	}
	state, err = c.LoadState()
	if err != nil || len(state.IPAM) != 0 {
		t.Fatalf("deleted node retained: %+v, %v", state, err)
	}
}

func TestStatePreservesNetworksDroppedFromTopology(t *testing.T) {
	t.Parallel()

	paths := &clabtypes.TopoPaths{}
	if err := paths.SetLabDir(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	main := &clabtypes.MgmtNet{Network: "clab-lab-main"}
	oob := &clabtypes.MgmtNet{Network: "clab-lab-oob"}

	write := func(networks ...*clabtypes.MgmtNet) *LabState {
		t.Helper()
		c := &CLab{TopoPaths: paths, Config: &Config{Mgmt: main, MgmtNetworks: networks}}
		if err := c.WriteState(context.Background()); err != nil {
			t.Fatal(err)
		}
		state, err := c.LoadState()
		if err != nil {
			t.Fatal(err)
		}
		return state
	}

	state := write(main, oob)
	if got := state.MgmtNetworks; len(got) != 2 || got[0] != "clab-lab-main" ||
		got[1] != "clab-lab-oob" {
		t.Fatalf("MgmtNetworks = %v", got)
	}

	// Dropping a network from the topology keeps it recorded, so a later
	// destroy can still remove it.
	state = write(main)
	if got := state.MgmtNetworks; len(got) != 2 || got[0] != "clab-lab-main" ||
		got[1] != "clab-lab-oob" {
		t.Fatalf("dropped network lost from state: %v", got)
	}
}

func TestLegacyStateWithoutAllocationPreferences(t *testing.T) {
	paths := &clabtypes.TopoPaths{}
	if err := paths.SetLabDir(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(
		paths.StateFile(),
		[]byte("topology:\n  nodes:\n    node:\n      kind: linux\n"),
		0o644,
	); err != nil {
		t.Fatal(err)
	}
	c := &CLab{TopoPaths: paths}
	state, err := c.LoadState()
	if err != nil || state.Topology.Nodes["node"].Kind != "linux" || len(state.IPAM) != 0 {
		t.Fatalf("legacy state: %+v, %v", state, err)
	}
}

func TestClearDeployedTopologyRetainsAllocationState(t *testing.T) {
	paths := &clabtypes.TopoPaths{}
	if err := paths.SetLabDir(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	cfg := &clabtypes.NodeConfig{
		ShortName:       "node",
		MgmtIPv4Address: "192.0.2.5",
	}
	ctrl := gomock.NewController(t)
	node := clabmocksmocknodes.NewMockNode(ctrl)
	node.EXPECT().Config().Return(cfg).AnyTimes()
	topology := clabtypes.NewTopology()
	topology.Nodes["node"] = &clabtypes.NodeDefinition{Kind: "linux"}
	c := &CLab{
		TopoPaths: paths,
		Config: &Config{
			Topology: topology,
			Mgmt:     &clabtypes.MgmtNet{Network: "clab-lab", IPv4Subnet: "192.0.2.0/24"},
		},
		Nodes: map[string]clabnodes.Node{"node": node},
	}
	if err := c.WriteState(context.Background()); err != nil {
		t.Fatal(err)
	}

	if err := c.clearDeployedTopology(); err != nil {
		t.Fatal(err)
	}
	state, err := c.LoadState()
	if err != nil {
		t.Fatal(err)
	}
	if state.Topology != nil {
		t.Fatalf("topology baseline not cleared: %+v", state.Topology)
	}
	if state.IPAM["node"].IPv4 != "192.0.2.5" {
		t.Fatalf("IPAM preference lost: %+v", state.IPAM)
	}
	if len(state.MgmtNetworks) != 1 || state.MgmtNetworks[0] != "clab-lab" {
		t.Fatalf("mgmt networks lost: %+v", state.MgmtNetworks)
	}

	// Clearing again is idempotent and keeps the retained fields.
	if err := c.clearDeployedTopology(); err != nil {
		t.Fatal(err)
	}
	state, err = c.LoadState()
	if err != nil {
		t.Fatal(err)
	}
	if state.Topology != nil || state.IPAM["node"].IPv4 != "192.0.2.5" {
		t.Fatalf("second clear changed retained state: %+v", state)
	}
}

func TestClearDeployedTopologyWithoutStateFile(t *testing.T) {
	paths := &clabtypes.TopoPaths{}
	if err := paths.SetLabDir(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	c := &CLab{TopoPaths: paths}
	if err := c.clearDeployedTopology(); err != nil {
		t.Fatal(err)
	}
}

func TestStateRecordsLinkEndpoints(t *testing.T) {
	paths := &clabtypes.TopoPaths{}
	if err := paths.SetLabDir(t.TempDir()); err != nil {
		t.Fatal(err)
	}

	l1 := &applyFakeLinkNode{name: "l1"}
	host := &applyFakeLinkNode{name: "host"}
	link := &applyFakeLink{}
	link.endpoints = []clablinks.Endpoint{
		clablinks.NewEndpointVeth(clablinks.NewEndpointGeneric(l1, "1/1/c3/1", link)),
		clablinks.NewEndpointVeth(clablinks.NewEndpointGeneric(host, "vx-l1_1-1-c3-1", link)),
		clablinks.NewEndpointVeth(clablinks.NewEndpointGeneric(host, "ve-l1_1-1-c3-1", link)),
	}

	c := &CLab{
		TopoPaths: paths,
		Config:    &Config{Topology: clabtypes.NewTopology(), Mgmt: &clabtypes.MgmtNet{}},
		Links:     map[int]clablinks.Link{0: link},
	}
	if err := c.WriteState(context.Background()); err != nil {
		t.Fatal(err)
	}

	state, err := c.LoadState()
	if err != nil {
		t.Fatal(err)
	}

	want := []StateEndpoint{
		{Node: "host", Interface: "ve-l1_1-1-c3-1"},
		{Node: "host", Interface: "vx-l1_1-1-c3-1"},
		{Node: "l1", Interface: "1/1/c3/1"},
	}
	if !slices.Equal(state.Endpoints, want) {
		t.Fatalf("recorded endpoints = %v, want %v", state.Endpoints, want)
	}

	plan := newApplyPlan(nil, state)
	if _, known := plan.knownEndpointSet()[applyEndpointKey{node: "l1", iface: "1/1/c3/1"}]; !known {
		t.Fatal("recorded endpoint is not known to the apply plan")
	}
}
