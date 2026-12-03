package core

import (
	"context"
	"os"
	"runtime"
	"slices"
	"testing"

	"github.com/containernetworking/plugins/pkg/ns"
	clablinks "github.com/srl-labs/containerlab/links"
	clabmocksmocknodes "github.com/srl-labs/containerlab/mocks/mocknodes"
	clabnodes "github.com/srl-labs/containerlab/nodes"
	clabtypes "github.com/srl-labs/containerlab/types"
	"github.com/vishvananda/netlink"
	"github.com/vishvananda/netns"
	"go.uber.org/mock/gomock"
)

// labScopedMockNode is a node in the host namespace of the given lab.
type labScopedMockNode struct {
	*clabmocksmocknodes.MockNode
	lab string
}

func (n labScopedMockNode) OwnershipLab() string {
	return n.lab
}

// newSharedBridgeNode returns the bridge node br-shared of lab, running namespace work in the
// namespace of the calling thread.
func newSharedBridgeNode(t *testing.T, lab string) labScopedMockNode {
	t.Helper()

	node := clabmocksmocknodes.NewMockNode(gomock.NewController(t))
	node.EXPECT().Config().Return(&clabtypes.NodeConfig{
		ShortName:            "br-shared",
		Kind:                 "bridge",
		IsRootNamespaceBased: true,
	}).AnyTimes()
	node.EXPECT().LinkApplyMode(gomock.Any()).Return(clabnodes.LinkApplyModeLive).AnyTimes()
	node.EXPECT().GetShortName().Return("br-shared").AnyTimes()
	node.EXPECT().GetLinkEndpointType().Return(clablinks.LinkEndpointType(
		clablinks.LinkEndpointTypeBridge,
	)).AnyTimes()
	node.EXPECT().ExecFunction(gomock.Any(), gomock.Any()).DoAndReturn(
		func(_ context.Context, f func(ns.NetNS) error) error { return f(nil) },
	).AnyTimes()

	return labScopedMockNode{MockNode: node, lab: lab}
}

func sharedBridgeState(ifaces ...string) *LabState {
	topo := clabtypes.NewTopology()
	for _, iface := range ifaces {
		topo.Links = append(topo.Links, &clablinks.LinkDefinition{
			Link: &clablinks.LinkVEthRaw{
				Endpoints: []*clablinks.EndpointRaw{
					clablinks.NewEndpointRaw("n2", iface, ""),
					clablinks.NewEndpointRaw("br-shared", iface, ""),
				},
			},
		})
	}
	return &LabState{Topology: topo}
}

// Reconciling lab2 on a bridge it shares with lab1 must not plan lab1's ports as deleted
// endpoints, https://github.com/srl-labs/containerlab/issues/3613.
func TestApplyDoesNotDeleteOtherLabsPortsOnSharedBridge(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("requires root to create network namespaces")
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	origin, err := netns.Get()
	if err != nil {
		t.Fatal(err)
	}
	defer origin.Close()
	defer func() { _ = netns.Set(origin) }()

	shared, err := netns.New()
	if err != nil {
		t.Fatal(err)
	}
	defer shared.Close()

	if err := netlink.LinkAdd(
		&netlink.Bridge{LinkAttrs: netlink.LinkAttrs{Name: "br-shared"}},
	); err != nil {
		t.Fatal(err)
	}
	br, err := netlink.LinkByName("br-shared")
	if err != nil {
		t.Fatal(err)
	}

	lab1 := newSharedBridgeNode(t, "lab1")
	lab2 := newSharedBridgeNode(t, "lab2")
	// earlier releases marked ports without the lab name
	earlier := newSharedBridgeNode(t, "")

	ctx := context.Background()
	for _, port := range []struct {
		name  string
		owner clablinks.Node
	}{
		{name: "p1", owner: lab1},
		{name: "p2", owner: lab2},
		// lab2's port, since removed from its topology
		{name: "p3", owner: earlier},
		// lab1's port
		{name: "p4", owner: earlier},
		// lab2's port, since removed from its topology
		{name: "p5", owner: lab2},
	} {
		tmpName := "tmp-" + port.name
		if err := netlink.LinkAdd(&netlink.Dummy{
			LinkAttrs: netlink.LinkAttrs{Name: tmpName, MasterIndex: br.Attrs().Index},
		}); err != nil {
			t.Fatal(err)
		}
		link, err := netlink.LinkByName(tmpName)
		if err != nil {
			t.Fatal(err)
		}
		ep := clablinks.NewEndpointBridge(
			clablinks.NewEndpointGeneric(port.owner, port.name, nil),
			false,
		)
		if err := clablinks.SetNameMACAndUpInterface(ctx, link, ep)(nil); err != nil {
			t.Fatal(err)
		}
	}

	c := &CLab{Nodes: map[string]clabnodes.Node{"br-shared": lab2}}
	plan := newApplyPlan(
		map[string]*runtimeNodeGroup{"br-shared": {name: "br-shared", rootNamespaceBased: true}},
		sharedBridgeState("p2", "p3", "p5"),
	)
	plan.desiredEndpointSet[applyEndpointKey{node: "br-shared", iface: "p2"}] = struct{}{}

	if err := c.discoverLiveApplyEndpoints(ctx, plan); err != nil {
		t.Fatal(err)
	}
	if err := c.validateDesiredEndpointOwnership(ctx, plan); err != nil {
		t.Fatal(err)
	}
	c.planDeletedEndpoints(ctx, plan)

	var stale []string
	for _, ref := range plan.staleEndpoints {
		if ref.bestEffort {
			continue
		}
		stale = append(stale, ref.key.String())
	}
	if want := []string{"br-shared:p3", "br-shared:p5"}; !slices.Equal(stale, want) {
		t.Fatalf("stale endpoints = %v, want %v", stale, want)
	}

	// A port name that lab1 already uses on the shared bridge is rejected, not taken over.
	plan.desiredEndpointSet[applyEndpointKey{node: "br-shared", iface: "p1"}] = struct{}{}
	if err := c.validateDesiredEndpointOwnership(ctx, plan); err == nil {
		t.Fatal("expected a port of another lab to fail ownership validation")
	}
}
