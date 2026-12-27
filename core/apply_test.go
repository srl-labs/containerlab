package core

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/containernetworking/plugins/pkg/ns"
	clabconstants "github.com/srl-labs/containerlab/constants"
	clablinks "github.com/srl-labs/containerlab/links"
	clabmocksmocknodes "github.com/srl-labs/containerlab/mocks/mocknodes"
	clabmocksmockruntime "github.com/srl-labs/containerlab/mocks/mockruntime"
	clabnodes "github.com/srl-labs/containerlab/nodes"
	clabnodesstate "github.com/srl-labs/containerlab/nodes/state"
	clabruntime "github.com/srl-labs/containerlab/runtime"
	clabruntimedocker "github.com/srl-labs/containerlab/runtime/docker"
	clabtypes "github.com/srl-labs/containerlab/types"
	"github.com/vishvananda/netlink"
	"go.uber.org/mock/gomock"
)

type applyFakeLinkNode struct {
	name      string
	endpoints []clablinks.Endpoint
}

func (n *applyFakeLinkNode) AddLinkToContainer(
	_ context.Context,
	_ netlink.Link,
	_ func(ns.NetNS) error,
) error {
	return nil
}

func (n *applyFakeLinkNode) AddEndpoint(e clablinks.Endpoint) error {
	n.endpoints = append(n.endpoints, e)
	return nil
}

func (n *applyFakeLinkNode) AdoptEndpoint(e clablinks.Endpoint) error {
	n.endpoints = append(n.endpoints, e)
	e.SetNode(n)
	return nil
}

func (n *applyFakeLinkNode) ReleaseEndpoint(e clablinks.Endpoint) error {
	for i, ep := range n.endpoints {
		if ep == e {
			n.endpoints = append(n.endpoints[:i], n.endpoints[i+1:]...)
			break
		}
	}
	return nil
}

func (*applyFakeLinkNode) GetLinkEndpointType() clablinks.LinkEndpointType {
	return clablinks.LinkEndpointTypeVeth
}

func (n *applyFakeLinkNode) GetShortName() string {
	return n.name
}

func (n *applyFakeLinkNode) GetEndpoints() []clablinks.Endpoint {
	return n.endpoints
}

func (*applyFakeLinkNode) ExecFunction(context.Context, func(ns.NetNS) error) error {
	return nil
}

func (*applyFakeLinkNode) GetState() clabnodesstate.NodeState {
	return clabnodesstate.Deployed
}

func (*applyFakeLinkNode) Delete(context.Context) error {
	return nil
}

type applyFakeLink struct {
	linkType        clablinks.LinkType
	endpoints       []clablinks.Endpoint
	deployCalls     int
	postDeployCalls int
}

func (l *applyFakeLink) Deploy(context.Context, clablinks.Endpoint) error {
	l.deployCalls++
	return nil
}

func (l *applyFakeLink) PostDeploy(context.Context) error {
	l.postDeployCalls++
	return nil
}

func (*applyFakeLink) Remove(context.Context) error {
	return nil
}

func (l *applyFakeLink) GetType() clablinks.LinkType {
	return l.linkType
}

func (l *applyFakeLink) GetEndpoints() []clablinks.Endpoint {
	return l.endpoints
}

func (l *applyFakeLink) GetRuntimeEndpoints() []clablinks.Endpoint {
	return l.endpoints
}

func (*applyFakeLink) GetMTU() int {
	return 0
}

func (*applyFakeLink) GetVars() map[string]any {
	return nil
}

func TestDeployLinksUsesEndpointOwnership(t *testing.T) {
	node := &applyFakeLinkNode{name: "n1"}
	link := &applyFakeLink{linkType: clablinks.LinkTypeDummy}
	link.endpoints = []clablinks.Endpoint{
		clablinks.NewEndpointDummy(clablinks.NewEndpointGeneric(node, "eth1", link)),
	}

	if err := (&CLab{}).DeployLinks(context.Background(), []clablinks.Link{link}); err != nil {
		t.Fatal(err)
	}
	if link.deployCalls != 1 || link.postDeployCalls != 1 {
		t.Fatalf(
			"deploy calls = %d, post-deploy calls = %d",
			link.deployCalls,
			link.postDeployCalls,
		)
	}
}

func TestDeployLinksPostDeploysSelectedNodeWithoutLinks(t *testing.T) {
	t.Parallel()

	ctrl := gomock.NewController(t)
	node := clabmocksmocknodes.NewMockNode(ctrl)
	node.EXPECT().PostDeployEndpoints(gomock.Any()).Return(nil)

	c := &CLab{Nodes: map[string]clabnodes.Node{"n1": node}}
	if err := c.deployLinks(context.Background(), nil, []string{"n1"}); err != nil {
		t.Fatal(err)
	}
}

func TestApplyRequiresTopologyFile(t *testing.T) {
	t.Parallel()

	c, err := NewContainerLab(WithLabNameOnly("lab"))
	if err != nil {
		t.Fatal(err)
	}

	_, err = c.Apply(context.Background(), &ApplyOptions{})
	if err == nil {
		t.Fatal("expected apply to fail without a topology file")
	}
	if !strings.Contains(err.Error(), "requires a topology file") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestApplyDryRunPlansDeployWhenLabMissing(t *testing.T) {
	t.Parallel()

	ctrl := gomock.NewController(t)

	c, err := NewContainerLab(WithTopoPath("test_data/topo1.yml", nil))
	if err != nil {
		t.Fatal(err)
	}

	mockRuntime := clabmocksmockruntime.NewMockContainerRuntime(ctrl)
	c.Runtimes[clabruntimedocker.RuntimeName] = mockRuntime
	c.globalRuntimeName = clabruntimedocker.RuntimeName

	mockRuntime.EXPECT().
		ListContainers(gomock.Any(), gomock.Any()).
		Return(nil, nil)

	result, err := c.Apply(context.Background(), &ApplyOptions{dryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	if !result.DeployedLab {
		t.Fatal("expected apply dry-run to plan lab deployment")
	}
	if result.LabName != c.Config.Name {
		t.Fatalf("planned lab name %q, want %q", result.LabName, c.Config.Name)
	}
}

func TestApplyWritesStateForNoChanges(t *testing.T) {
	t.Parallel()

	ctrl := gomock.NewController(t)
	mockRuntime := clabmocksmockruntime.NewMockContainerRuntime(ctrl)
	mockNode := clabmocksmocknodes.NewMockNode(ctrl)

	labDir := t.TempDir()
	topoFile := filepath.Join(labDir, "noop.clab.yml")
	if err := os.WriteFile(topoFile, []byte("name: noop\n"), 0o644); err != nil {
		t.Fatalf("failed to write topology file: %v", err)
	}
	topoPaths, err := clabtypes.NewTopoPaths(topoFile, nil)
	if err != nil {
		t.Fatalf("failed to create topo paths: %v", err)
	}
	if err := topoPaths.SetLabDir(labDir); err != nil {
		t.Fatalf("failed to set lab dir: %v", err)
	}

	nodeCfg := &clabtypes.NodeConfig{
		ShortName: "n1",
		LongName:  "clab-noop-n1",
	}
	diff := &clabtypes.TopologyDiff{}

	mockRuntime.EXPECT().
		ListContainers(gomock.Any(), gomock.Any()).
		Return([]clabruntime.GenericContainer{
			{
				Labels: map[string]string{
					clabconstants.NodeName:      "n1",
					clabconstants.NodeMgmtNetBr: "br-test",
				},
			},
		}, nil)
	mockNode.EXPECT().Config().Return(nodeCfg).AnyTimes()
	mockNode.EXPECT().CheckDeploymentConditions(gomock.Any()).Return(nil)
	mockNode.EXPECT().ComputeDiff(gomock.Any(), gomock.Any()).Return(diff)
	mockNode.EXPECT().
		GetReconcilePlan(gomock.Any(), diff).
		Return(&clabnodes.ReconcileResult{Action: clabtypes.TopologyDiffActionNone}, nil)
	mockNode.EXPECT().GetContainerStatus(gomock.Any()).Return(clabruntime.Running).AnyTimes()
	mockNode.EXPECT().ExecFunction(gomock.Any(), gomock.Any()).Return(nil)
	mockNode.EXPECT().
		Reconcile(gomock.Any(), diff).
		Return(&clabnodes.ReconcileResult{Action: clabtypes.TopologyDiffActionNone}, nil)
	mockRuntime.EXPECT().SyncMgmtHostRoutes(gomock.Any()).Return(nil)

	topo := clabtypes.NewTopology()
	topo.Nodes["n1"] = &clabtypes.NodeDefinition{Kind: "linux", Image: "alpine:latest"}

	c := &CLab{
		Config: &Config{
			Name:     "noop",
			Mgmt:     &clabtypes.MgmtNet{Driver: clabtypes.MgmtDriverMacvlan},
			Topology: topo,
		},
		TopoPaths: topoPaths,
		Nodes: map[string]clabnodes.Node{
			"n1": mockNode,
		},
		Links: map[int]clablinks.Link{},
		Runtimes: map[string]clabruntime.ContainerRuntime{
			clabruntimedocker.RuntimeName: mockRuntime,
		},
		globalRuntimeName: clabruntimedocker.RuntimeName,
	}

	result, err := c.Apply(context.Background(), &ApplyOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if result.DeployedLab {
		t.Fatal("expected no-op apply, got deploy result")
	}
	if _, err := os.Stat(topoPaths.StateFile()); err != nil {
		t.Fatalf("expected no-op apply to write state file: %v", err)
	}
}

func TestApplyPlanLinkNeedsDeploy(t *testing.T) {
	t.Parallel()

	n1 := &applyFakeLinkNode{name: "n1"}
	n2 := &applyFakeLinkNode{name: "n2"}
	link := clablinks.NewLinkVEth()
	ep1 := clablinks.NewEndpointVeth(clablinks.NewEndpointGeneric(n1, "eth1", link))
	ep2 := clablinks.NewEndpointVeth(clablinks.NewEndpointGeneric(n2, "eth1", link))
	link.Endpoints = []clablinks.Endpoint{ep1, ep2}

	tests := []struct {
		name       string
		live       map[applyEndpointKey]struct{}
		addedNode  map[string]struct{}
		parkedNode map[string]struct{}
		startNode  map[string]struct{}
		want       bool
	}{
		{
			name: "all endpoints live",
			live: map[applyEndpointKey]struct{}{
				{node: "n1", iface: "eth1"}: {},
				{node: "n2", iface: "eth1"}: {},
			},
			want: false,
		},
		{
			name: "one endpoint missing",
			live: map[applyEndpointKey]struct{}{
				{node: "n1", iface: "eth1"}: {},
			},
			want: true,
		},
		{
			name: "endpoint belongs to added node",
			live: map[applyEndpointKey]struct{}{
				{node: "n1", iface: "eth1"}: {},
				{node: "n2", iface: "eth1"}: {},
			},
			addedNode: map[string]struct{}{"n2": {}},
			want:      true,
		},
		{
			name: "parked recreated node preserves live link",
			live: map[applyEndpointKey]struct{}{
				{node: "n1", iface: "eth1"}: {},
				{node: "n2", iface: "eth1"}: {},
			},
			// n2 is recreated but parked, so its existing link is preserved, not redeployed.
			parkedNode: map[string]struct{}{"n2": {}},
			want:       false,
		},
		{
			name: "parked node still deploys a new (non-live) link",
			live: map[applyEndpointKey]struct{}{
				{node: "n1", iface: "eth1"}: {},
			},
			parkedNode: map[string]struct{}{"n2": {}},
			want:       true,
		},
		{
			name: "stopped node with preserved endpoint keeps existing link",
			live: map[applyEndpointKey]struct{}{
				{node: "n1", iface: "eth1"}: {},
				{node: "n2", iface: "eth1"}: {},
			},
			startNode: map[string]struct{}{"n2": {}},
			want:      false,
		},
		{
			name: "stopped node with missing endpoint deploys link",
			live: map[applyEndpointKey]struct{}{
				{node: "n1", iface: "eth1"}: {},
			},
			startNode: map[string]struct{}{"n2": {}},
			want:      true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			plan := newApplyPlan(nil, nil)
			if tt.addedNode != nil {
				plan.addedNodeSet = tt.addedNode
			}
			if tt.parkedNode != nil {
				plan.parkedNodeSet = tt.parkedNode
			}
			if tt.startNode != nil {
				plan.startNodeSet = tt.startNode
			}
			if tt.live != nil {
				plan.liveEndpointSet = tt.live
			}

			if got := plan.linkNeedsDeploy(link); got != tt.want {
				t.Fatalf("linkNeedsDeploy() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestApplyPlanLinkNeedsDeployRejectsMismatchedVethPeer(t *testing.T) {
	t.Parallel()

	n1 := &applyFakeLinkNode{name: "n1"}
	n2 := &applyFakeLinkNode{name: "n2"}
	link := clablinks.NewLinkVEth()
	ep1 := clablinks.NewEndpointVeth(clablinks.NewEndpointGeneric(n1, "eth1", link))
	ep2 := clablinks.NewEndpointVeth(clablinks.NewEndpointGeneric(n2, "eth1", link))
	link.Endpoints = []clablinks.Endpoint{ep1, ep2}

	plan := newApplyPlan(nil, nil)
	plan.liveEndpointSet = map[applyEndpointKey]struct{}{
		{node: "n1", iface: "eth1"}: {},
		{node: "n2", iface: "eth1"}: {},
	}
	plan.liveEndpointInfo = map[applyEndpointKey]clablinks.OwnedInterface{
		{node: "n1", iface: "eth1"}: {Name: "eth1", Index: 11, PeerIndex: 21},
		{node: "n2", iface: "eth1"}: {Name: "eth1", Index: 22, PeerIndex: 11},
	}

	if !plan.linkNeedsDeploy(link) {
		t.Fatal("expected link with mismatched live peers to be redeployed")
	}

	plan.liveEndpointInfo[applyEndpointKey{node: "n1", iface: "eth1"}] = clablinks.OwnedInterface{
		Name: "eth1", Index: 11, PeerIndex: 22,
	}
	if plan.linkNeedsDeploy(link) {
		t.Fatal("expected link with matching live peers to be preserved")
	}
}

type applyFakeBridgeLinkNode struct {
	applyFakeLinkNode
}

func (*applyFakeBridgeLinkNode) GetLinkEndpointType() clablinks.LinkEndpointType {
	return clablinks.LinkEndpointTypeBridge
}

func TestApplyPlanLinkNeedsDeployChecksMgmtNetBridge(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		bridge string
		master string
		want   bool
	}{
		{
			name:   "attached to the resolved bridge",
			bridge: "br-lab",
			master: "br-lab",
			want:   false,
		},
		{
			name:   "moved to another management network",
			bridge: "br-oob",
			master: "br-lab",
			want:   true,
		},
		{
			name:   "unresolved bridge",
			bridge: "",
			master: "br-lab",
			want:   false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			mgmt := &applyFakeBridgeLinkNode{applyFakeLinkNode{name: tt.bridge}}
			n1 := &applyFakeLinkNode{name: "n1"}
			link := clablinks.NewLinkVEth()
			brEp := clablinks.NewEndpointBridge(
				clablinks.NewEndpointGeneric(mgmt, "n1-eth1", link),
				true,
			)
			nodeEp := clablinks.NewEndpointVeth(clablinks.NewEndpointGeneric(n1, "eth1", link))
			link.Endpoints = []clablinks.Endpoint{brEp, nodeEp}

			brKey := applyEndpointKey{node: "mgmt-net", iface: "n1-eth1"}
			nodeKey := applyEndpointKey{node: "n1", iface: "eth1"}
			plan := newApplyPlan(nil, nil)
			plan.liveEndpointSet = map[applyEndpointKey]struct{}{brKey: {}, nodeKey: {}}
			plan.liveEndpointInfo = map[applyEndpointKey]clablinks.OwnedInterface{
				brKey: {
					Name:       "n1-eth1",
					Index:      11,
					PeerIndex:  21,
					MasterName: tt.master,
				},
				nodeKey: {Name: "eth1", Index: 21, PeerIndex: 11},
			}

			if got := plan.linkNeedsDeploy(link); got != tt.want {
				t.Fatalf("linkNeedsDeploy() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestPlanRecreatedNodeLinksDeploysAllTouchingLinks(t *testing.T) {
	t.Parallel()

	n1 := &applyFakeLinkNode{name: "n1"}
	n2 := &applyFakeLinkNode{name: "n2"}
	n3 := &applyFakeLinkNode{name: "n3"}

	link1 := clablinks.NewLinkVEth()
	link1.Endpoints = []clablinks.Endpoint{
		clablinks.NewEndpointVeth(clablinks.NewEndpointGeneric(n1, "eth1", link1)),
		clablinks.NewEndpointVeth(clablinks.NewEndpointGeneric(n2, "eth1", link1)),
	}
	link2 := clablinks.NewLinkVEth()
	link2.Endpoints = []clablinks.Endpoint{
		clablinks.NewEndpointVeth(clablinks.NewEndpointGeneric(n3, "eth1", link2)),
		clablinks.NewEndpointVeth(clablinks.NewEndpointGeneric(n1, "eth2", link2)),
	}

	c := &CLab{
		Links: map[int]clablinks.Link{
			0: link1,
			1: link2,
		},
	}
	plan := newApplyPlan(nil, nil)
	plan.recreatedNodeSet = map[string]struct{}{"n1": {}}
	plan.plannedLinkSet = map[int]struct{}{1: {}}
	plan.addedLinks = []clablinks.Link{link2}

	c.planRecreatedNodeLinks(plan)

	if got, want := len(plan.addedLinks), 2; got != want {
		t.Fatalf("planned links = %d, want %d", got, want)
	}
	if plan.addedLinks[0] != link2 {
		t.Fatalf("expected pre-planned link to stay first")
	}
	if plan.addedLinks[1] != link1 {
		t.Fatalf("expected unchanged recreated-node link to be planned")
	}
	result := applyResultFromPlan(plan)
	if got, want := len(result.AddedLinks), 2; got != want {
		t.Fatalf("reported added links = %d, want %d", got, want)
	}
}

func TestPlanStoppedNodesSkipsExternallyManagedNodes(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	ctrl := gomock.NewController(t)
	managedNode := clabmocksmocknodes.NewMockNode(ctrl)
	externalNode := clabmocksmocknodes.NewMockNode(ctrl)
	managedNode.EXPECT().GetContainerStatus(ctx).Return(clabruntime.Stopped)

	c := &CLab{
		Nodes: map[string]clabnodes.Node{
			"managed":  managedNode,
			"external": externalNode,
		},
	}
	plan := newApplyPlan(map[string]*runtimeNodeGroup{
		"managed":  {},
		"external": {external: true},
	}, nil)

	c.planStoppedNodes(ctx, plan)

	if got, want := sortedStringSet(
		plan.startNodeSet,
	), []string{
		"managed",
	}; !slices.Equal(
		got,
		want,
	) {
		t.Fatalf("nodes planned for start = %v, want %v", got, want)
	}
}

func TestDiscoverLiveApplyEndpointsRejectsStoppedExternalNode(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	ctrl := gomock.NewController(t)
	externalNode := clabmocksmocknodes.NewMockNode(ctrl)
	externalNode.EXPECT().GetContainerStatus(ctx).Return(clabruntime.Stopped)

	c := &CLab{
		Nodes: map[string]clabnodes.Node{"external": externalNode},
	}
	plan := newApplyPlan(map[string]*runtimeNodeGroup{
		"external": {external: true},
	}, nil)

	err := c.discoverLiveApplyEndpoints(ctx, plan)
	if err == nil || !strings.Contains(err.Error(), "start it outside containerlab") {
		t.Fatalf("error = %v, want external lifecycle guidance", err)
	}
}

func TestPlanDeletedEndpointsUsesDiscoveredEndpointNode(t *testing.T) {
	t.Parallel()

	parkingNode := &applyFakeLinkNode{name: "parking-n1"}
	plan := newApplyPlan(nil, nil)
	plan.liveEndpointSet = map[applyEndpointKey]struct{}{
		{node: "n1", iface: "eth1"}: {},
	}
	plan.endpointNodes = map[string]clablinks.Node{
		"n1": parkingNode,
	}

	c := &CLab{}
	c.planDeletedEndpoints(context.Background(), plan)

	if len(plan.staleEndpoints) != 1 {
		t.Fatalf("stale endpoints = %d, want 1", len(plan.staleEndpoints))
	}
	if plan.staleEndpoints[0].node != parkingNode {
		t.Fatalf(
			"stale endpoint delete node = %v, want discovered endpoint node",
			plan.staleEndpoints[0].node,
		)
	}
}

func TestApplyNodeLinkApplyMode(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		mode     clabnodes.LinkApplyMode
		override clabnodes.LinkApplyMode
		want     clabnodes.LinkApplyMode
	}{
		{
			name: "live node",
			mode: clabnodes.LinkApplyModeLive,
			want: clabnodes.LinkApplyModeLive,
		},
		{
			name: "restart node",
			mode: clabnodes.LinkApplyModeRestart,
			want: clabnodes.LinkApplyModeRestart,
		},
		{
			name: "recreate node",
			mode: clabnodes.LinkApplyModeRecreate,
			want: clabnodes.LinkApplyModeRecreate,
		},
		{
			name: "invalid mode defaults to recreate",
			mode: clabnodes.LinkApplyMode("invalid"),
			want: clabnodes.LinkApplyModeRecreate,
		},
		{
			name: "node without mode defaults to recreate",
			want: clabnodes.LinkApplyModeRecreate,
		},
		{
			name:     "override upgrades recreate kind to live",
			mode:     clabnodes.LinkApplyModeRecreate,
			override: clabnodes.LinkApplyModeLive,
			want:     clabnodes.LinkApplyModeLive,
		},
		{
			name:     "override restricts live kind to recreate",
			mode:     clabnodes.LinkApplyModeLive,
			override: clabnodes.LinkApplyModeRecreate,
			want:     clabnodes.LinkApplyModeRecreate,
		},
		{
			name:     "invalid override falls back to kind mode",
			mode:     clabnodes.LinkApplyModeRestart,
			override: clabnodes.LinkApplyMode("hotplug"),
			want:     clabnodes.LinkApplyModeRestart,
		},
		{
			name:     "override on node without declared mode",
			override: clabnodes.LinkApplyModeLive,
			want:     clabnodes.LinkApplyModeLive,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			mockNode := clabmocksmocknodes.NewMockNode(ctrl)
			mockNode.EXPECT().Config().Return(&clabtypes.NodeConfig{
				ShortName:     "n1",
				LinkApplyMode: tt.override,
			}).AnyTimes()
			mockNode.EXPECT().LinkApplyMode(gomock.Any()).Return(tt.mode)

			if got := clabnodes.LinkApplyModeForNode(
				context.Background(),
				mockNode,
			); got != tt.want {
				t.Fatalf("LinkApplyModeForNode() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestPlanAffectedApplyNode(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name          string
		change        string
		mode          clabnodes.LinkApplyMode
		wantRestart   bool
		wantRecreated bool
	}{
		{
			name:   "added link on live capable node skips lifecycle",
			change: "added link",
			mode:   clabnodes.LinkApplyModeLive,
		},
		{
			name:   "deleted endpoint on live capable node skips lifecycle",
			change: "deleted endpoint",
			mode:   clabnodes.LinkApplyModeLive,
		},
		{
			name:        "added link on restart node restarts",
			change:      "added link",
			mode:        clabnodes.LinkApplyModeRestart,
			wantRestart: true,
		},
		{
			name:          "deleted endpoint on default node recreates",
			change:        "deleted endpoint",
			mode:          clabnodes.LinkApplyModeRecreate,
			wantRecreated: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			mockNode := clabmocksmocknodes.NewMockNode(ctrl)

			c := &CLab{
				Nodes: map[string]clabnodes.Node{
					"n1": mockNode,
				},
			}
			mockNode.EXPECT().Config().Return(&clabtypes.NodeConfig{}).AnyTimes()
			mockNode.EXPECT().LinkApplyMode(gomock.Any()).Return(tt.mode)
			plan := newApplyPlan(nil, nil)

			c.planAffectedApplyNode(context.Background(), plan, "n1", tt.change)

			_, restart := plan.linkRestartNodeSet["n1"]
			if restart != tt.wantRestart {
				t.Fatalf("restart = %v, want %v", restart, tt.wantRestart)
			}

			_, recreated := plan.recreatedNodeSet["n1"]
			if recreated != tt.wantRecreated {
				t.Fatalf("recreated = %v, want %v", recreated, tt.wantRecreated)
			}

			deployNode := strings.Join(plan.deployNodeNames(), ",") == "n1"
			if deployNode != tt.wantRecreated {
				t.Fatalf("deploy node = %v, want %v", deployNode, tt.wantRecreated)
			}

			reason, hasReason := plan.nodeChangeReasons["n1"]
			wantReason := tt.wantRestart || tt.wantRecreated
			if hasReason != wantReason {
				t.Fatalf("change reason recorded = %v, want %v", hasReason, wantReason)
			}
			if hasReason && reason != tt.change {
				t.Fatalf("change reason = %q, want %q", reason, tt.change)
			}
		})
	}
}

func TestPlanAffectedApplyNodeIgnoresExternalLifecycleOverride(t *testing.T) {
	t.Parallel()

	ctrl := gomock.NewController(t)
	externalNode := clabmocksmocknodes.NewMockNode(ctrl)
	externalNode.EXPECT().Config().Return(&clabtypes.NodeConfig{
		LinkApplyMode: clabnodes.LinkApplyModeRestart,
	}).AnyTimes()
	externalNode.EXPECT().
		LinkApplyMode(gomock.Any()).
		Return(clabnodes.LinkApplyModeLive).
		AnyTimes()

	c := &CLab{
		Nodes: map[string]clabnodes.Node{"external": externalNode},
	}
	plan := newApplyPlan(map[string]*runtimeNodeGroup{
		"external": {external: true},
	}, nil)

	c.planAffectedApplyNode(context.Background(), plan, "external", "added link")

	if len(plan.linkRestartNodeSet) != 0 || len(plan.recreatedNodeSet) != 0 {
		t.Fatalf(
			"external node received lifecycle action: restart=%v recreate=%v",
			plan.linkRestartNodeSet,
			plan.recreatedNodeSet,
		)
	}
}

func TestPlanNodeReconciliationKeepsRecreateAction(t *testing.T) {
	t.Parallel()

	ctrl := gomock.NewController(t)
	mockNode := clabmocksmocknodes.NewMockNode(ctrl)
	diff := &clabtypes.TopologyDiff{}

	mockNode.EXPECT().ComputeDiff(gomock.Any(), gomock.Any()).Return(diff)
	mockNode.EXPECT().
		GetReconcilePlan(gomock.Any(), diff).
		Return(&clabnodes.ReconcileResult{Action: clabtypes.TopologyDiffActionRecreate}, nil)

	topo := clabtypes.NewTopology()
	topo.Nodes["n1"] = &clabtypes.NodeDefinition{Kind: "linux", Image: "img"}

	c := &CLab{
		Config: &Config{
			Topology: topo,
		},
		Nodes: map[string]clabnodes.Node{"n1": mockNode},
	}
	plan := newApplyPlan(map[string]*runtimeNodeGroup{"n1": {}}, nil)

	if err := c.planNodeReconciliation(context.Background(), plan); err != nil {
		t.Fatal(err)
	}

	if _, recreated := plan.recreatedNodeSet["n1"]; !recreated {
		t.Fatal("expected node reconciliation recreate action to be preserved")
	}
	if _, added := plan.addedNodeSet["n1"]; added {
		t.Fatal("did not expect recreated node to be reported as added")
	}
	if got := strings.Join(plan.deployNodeNames(), ","); got != "n1" {
		t.Fatalf("deploy nodes = %q, want n1", got)
	}
}

func TestResolveNodeConfigFromTopologyRuntimeOptions(t *testing.T) {
	registry := clabnodes.NewNodeRegistry()
	attributes := clabnodes.NewNodeRegistryEntryAttributes(nil, nil, nil).
		WithPrivilegedByDefault(false)
	if err := registry.Register([]string{"test"}, nil, attributes); err != nil {
		t.Fatal(err)
	}

	topo := clabtypes.NewTopology()
	topo.Nodes["n1"] = &clabtypes.NodeDefinition{
		Kind:         "test",
		Hostname:     "custom-host",
		CgroupnsMode: "host",
		CgroupParent: "/xform/my-lab/leaves",
		PidMode:      "host",
		Tmpfs:        map[string]string{"/run": "rw,nosuid"},
		SecurityOpts: []string{"seccomp=unconfined"},
	}

	cfg := (&CLab{Reg: registry}).resolveNodeConfigFromTopology(topo, "n1")
	if cfg.Privileged {
		t.Fatal("expected kind default to resolve to unprivileged")
	}
	if cfg.Hostname != "custom-host" {
		t.Fatalf("Hostname = %q, want custom-host", cfg.Hostname)
	}
	if cfg.CgroupnsMode != "host" {
		t.Fatalf("CgroupnsMode = %q, want host", cfg.CgroupnsMode)
	}
	if cfg.CgroupParent != "/xform/my-lab/leaves" {
		t.Fatalf("CgroupParent = %q, want /xform/my-lab/leaves", cfg.CgroupParent)
	}
	if cfg.PidMode != "host" {
		t.Fatalf("PidMode = %q, want host", cfg.PidMode)
	}
	if got := cfg.Tmpfs["/run"]; got != "rw,nosuid" {
		t.Fatalf("Tmpfs[/run] = %q, want rw,nosuid", got)
	}
	if !slices.Equal(cfg.SecurityOpts, []string{"seccomp=unconfined"}) {
		t.Fatalf("SecurityOpts = %v, want seccomp=unconfined", cfg.SecurityOpts)
	}
}

func TestNetworkModeContainerTarget(t *testing.T) {
	t.Parallel()

	tests := []struct {
		networkMode string
		want        string
	}{
		{networkMode: "", want: ""},
		{networkMode: "host", want: ""},
		{networkMode: "none", want: ""},
		{networkMode: "container:worker1", want: "worker1"},
	}

	for _, tt := range tests {
		t.Run(tt.networkMode, func(t *testing.T) {
			t.Parallel()
			if got := networkModeContainerTarget(tt.networkMode); got != tt.want {
				t.Fatalf(
					"networkModeContainerTarget(%q) = %q, want %q",
					tt.networkMode,
					got,
					tt.want,
				)
			}
		})
	}
}

func TestPlanNetworkModeCascadeForcesRecreate(t *testing.T) {
	t.Parallel()

	ctrl := gomock.NewController(t)
	target := clabmocksmocknodes.NewMockNode(ctrl)
	sidecar := clabmocksmocknodes.NewMockNode(ctrl)
	target.EXPECT().Config().Return(&clabtypes.NodeConfig{ShortName: "target"}).AnyTimes()
	sidecar.EXPECT().Config().Return(&clabtypes.NodeConfig{
		ShortName:   "sidecar",
		NetworkMode: "container:target",
	}).AnyTimes()

	c := &CLab{
		Nodes: map[string]clabnodes.Node{
			"target":  target,
			"sidecar": sidecar,
		},
	}
	plan := newApplyPlan(nil, nil)
	plan.recreatedNodeSet["target"] = struct{}{}
	plan.restartNodeSet["sidecar"] = struct{}{}

	c.planNetworkModeCascade(plan)

	if _, recreated := plan.recreatedNodeSet["sidecar"]; !recreated {
		t.Fatal("expected sidecar sharing the recreated node's netns to be recreated too")
	}
	if _, restarting := plan.restartNodeSet["sidecar"]; restarting {
		t.Fatal("expected sidecar to be removed from restartNodeSet once forced to recreate")
	}
	if _, hasReason := plan.nodeChangeReasons["sidecar"]; !hasReason {
		t.Fatal("expected a change reason to be recorded for the cascaded recreate")
	}
}

func TestPlanNetworkModeCascadeIsTransitive(t *testing.T) {
	t.Parallel()

	ctrl := gomock.NewController(t)
	target := clabmocksmocknodes.NewMockNode(ctrl)
	mid := clabmocksmocknodes.NewMockNode(ctrl)
	leaf := clabmocksmocknodes.NewMockNode(ctrl)
	target.EXPECT().Config().Return(&clabtypes.NodeConfig{ShortName: "target"}).AnyTimes()
	mid.EXPECT().Config().Return(&clabtypes.NodeConfig{
		ShortName:   "mid",
		NetworkMode: "container:target",
	}).AnyTimes()
	leaf.EXPECT().Config().Return(&clabtypes.NodeConfig{
		ShortName:   "leaf",
		NetworkMode: "container:mid",
	}).AnyTimes()

	c := &CLab{
		Nodes: map[string]clabnodes.Node{
			"target": target,
			"mid":    mid,
			"leaf":   leaf,
		},
	}
	plan := newApplyPlan(nil, nil)
	plan.recreatedNodeSet["target"] = struct{}{}

	c.planNetworkModeCascade(plan)

	if _, recreated := plan.recreatedNodeSet["leaf"]; !recreated {
		t.Fatal("expected recreate to cascade transitively through a chain of shared namespaces")
	}
}

func TestPlanNetworkModeCascadeIgnoresAddedNodes(t *testing.T) {
	t.Parallel()

	ctrl := gomock.NewController(t)
	target := clabmocksmocknodes.NewMockNode(ctrl)
	sidecar := clabmocksmocknodes.NewMockNode(ctrl)
	target.EXPECT().Config().Return(&clabtypes.NodeConfig{ShortName: "target"}).AnyTimes()
	sidecar.EXPECT().Config().Return(&clabtypes.NodeConfig{
		ShortName:   "sidecar",
		NetworkMode: "container:target",
	}).AnyTimes()

	c := &CLab{
		Nodes: map[string]clabnodes.Node{
			"target":  target,
			"sidecar": sidecar,
		},
	}
	plan := newApplyPlan(nil, nil)
	plan.recreatedNodeSet["target"] = struct{}{}
	plan.addedNodeSet["sidecar"] = struct{}{}

	c.planNetworkModeCascade(plan)

	if _, recreated := plan.recreatedNodeSet["sidecar"]; recreated {
		t.Fatal("a newly added sidecar should deploy fresh, not be marked recreated")
	}
}

func TestCheckApplyNetworkModeTargetsRejectsDeletedTarget(t *testing.T) {
	t.Parallel()

	ctrl := gomock.NewController(t)
	sidecar := clabmocksmocknodes.NewMockNode(ctrl)
	sidecar.EXPECT().Config().Return(&clabtypes.NodeConfig{
		ShortName:   "sidecar",
		NetworkMode: "container:worker1",
	}).AnyTimes()

	c := &CLab{
		Nodes: map[string]clabnodes.Node{"sidecar": sidecar},
	}
	plan := newApplyPlan(nil, nil)
	plan.deletedNodeSet["worker1"] = struct{}{}

	err := c.checkApplyNetworkModeTargets(plan)
	if err == nil {
		t.Fatal("expected error when a network-mode target is deleted but the dependent stays")
	}
	if !strings.Contains(err.Error(), "sidecar") || !strings.Contains(err.Error(), "worker1") {
		t.Fatalf("error = %v, want it to name both nodes", err)
	}
}

func TestCheckApplyNetworkModeTargetsNilPlan(t *testing.T) {
	t.Parallel()
	if err := (&CLab{}).checkApplyNetworkModeTargets(nil); err != nil {
		t.Fatalf("unexpected error for nil plan: %v", err)
	}
}

func TestPlanNetworkModeCascadeNilPlan(t *testing.T) {
	t.Parallel()
	(&CLab{}).planNetworkModeCascade(nil) // must not panic
}

func TestCheckApplyNetworkModeTargetsAllowsUnrelatedDeletion(t *testing.T) {
	t.Parallel()

	ctrl := gomock.NewController(t)
	sidecar := clabmocksmocknodes.NewMockNode(ctrl)
	sidecar.EXPECT().Config().Return(&clabtypes.NodeConfig{
		ShortName:   "sidecar",
		NetworkMode: "container:worker1",
	}).AnyTimes()

	c := &CLab{
		Nodes: map[string]clabnodes.Node{"sidecar": sidecar},
	}
	plan := newApplyPlan(nil, nil)
	plan.deletedNodeSet["unrelated"] = struct{}{}

	if err := c.checkApplyNetworkModeTargets(plan); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestPlanNodeReconciliationRejectsExternalRecreate(t *testing.T) {
	t.Parallel()

	ctrl := gomock.NewController(t)
	mockNode := clabmocksmocknodes.NewMockNode(ctrl)
	diff := &clabtypes.TopologyDiff{Fields: []string{"Env"}}

	mockNode.EXPECT().ComputeDiff(gomock.Any(), gomock.Any()).Return(diff)
	mockNode.EXPECT().
		GetReconcilePlan(gomock.Any(), diff).
		Return(&clabnodes.ReconcileResult{Action: clabtypes.TopologyDiffActionRecreate}, nil)

	topo := clabtypes.NewTopology()
	topo.Nodes["n1"] = &clabtypes.NodeDefinition{Kind: "ext-container"}
	c := &CLab{
		Config: &Config{Topology: topo},
		Nodes:  map[string]clabnodes.Node{"n1": mockNode},
	}
	plan := newApplyPlan(
		map[string]*runtimeNodeGroup{"n1": {external: true}},
		nil,
	)

	err := c.planNodeReconciliation(context.Background(), plan)
	if err == nil || !strings.Contains(err.Error(), "externally managed") {
		t.Fatalf("error = %v, want externally managed node error", err)
	}
}

// A bridge has no container to recreate, so a change of its settings, such as l2-transparency,
// asks for a redeployment of the lab.
func TestPlanNodeReconciliationRejectsBridgeConfigChange(t *testing.T) {
	t.Parallel()

	ctrl := gomock.NewController(t)
	mockNode := clabmocksmocknodes.NewMockNode(ctrl)
	diff := &clabtypes.TopologyDiff{Fields: []string{"KindSpecificConfig"}}

	mockNode.EXPECT().ComputeDiff(gomock.Any(), gomock.Any()).Return(diff)
	mockNode.EXPECT().
		GetReconcilePlan(gomock.Any(), diff).
		Return(&clabnodes.ReconcileResult{Action: clabtypes.TopologyDiffActionRecreate}, nil)

	topo := clabtypes.NewTopology()
	topo.Nodes["br1"] = &clabtypes.NodeDefinition{Kind: "bridge"}
	c := &CLab{
		Config: &Config{Topology: topo},
		Nodes:  map[string]clabnodes.Node{"br1": mockNode},
	}
	plan := newApplyPlan(
		map[string]*runtimeNodeGroup{"br1": {rootNamespaceBased: true}},
		nil,
	)

	err := c.planNodeReconciliation(context.Background(), plan)
	if err == nil {
		t.Fatal("expected the change of a bridge node to be rejected")
	}
	for _, want := range []string{`"br1"`, "KindSpecificConfig", "--reconfigure"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error = %v, want it to contain %q", err, want)
		}
	}
	if strings.Contains(err.Error(), "externally managed") {
		t.Fatalf("error = %v, a bridge node is not externally managed", err)
	}
}

func TestPlanApplyAddsNewRootNamespaceNode(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		inState   bool
		wantAdded bool
	}{
		"bridge added to running lab":   {inState: false, wantAdded: true},
		"bridge already in running lab": {inState: true, wantAdded: false},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			paths := &clabtypes.TopoPaths{}
			if err := paths.SetLabDir(t.TempDir()); err != nil {
				t.Fatal(err)
			}

			oldTopo := clabtypes.NewTopology()
			oldTopo.Nodes["l1"] = &clabtypes.NodeDefinition{Kind: "linux"}
			if tt.inState {
				oldTopo.Nodes["br1"] = &clabtypes.NodeDefinition{Kind: "bridge"}
			}
			stateLab := &CLab{
				Config:    &Config{Topology: oldTopo},
				TopoPaths: paths,
			}
			if err := stateLab.WriteState(context.Background()); err != nil {
				t.Fatal(err)
			}

			ctrl := gomock.NewController(t)
			br := clabmocksmocknodes.NewMockNode(ctrl)
			br.EXPECT().Config().Return(&clabtypes.NodeConfig{
				ShortName:            "br1",
				Kind:                 "bridge",
				IsRootNamespaceBased: true,
			}).AnyTimes()
			br.EXPECT().GetShortName().Return("br1").AnyTimes()
			br.EXPECT().ExecFunction(gomock.Any(), gomock.Any()).Return(nil).AnyTimes()
			if !tt.wantAdded {
				// Only nodes known to the previous topology are checked for drift.
				br.EXPECT().ComputeDiff(gomock.Any(), gomock.Any()).
					Return(&clabtypes.TopologyDiff{})
				br.EXPECT().GetReconcilePlan(gomock.Any(), gomock.Any()).
					Return(&clabnodes.ReconcileResult{}, nil)
			}

			newTopo := clabtypes.NewTopology()
			newTopo.Nodes["br1"] = &clabtypes.NodeDefinition{Kind: "bridge"}
			c := &CLab{
				Config:    &Config{Topology: newTopo},
				TopoPaths: paths,
				Nodes:     map[string]clabnodes.Node{"br1": br},
				Links:     map[int]clablinks.Link{},
			}

			plan, err := c.planApply(
				context.Background(),
				map[string]*runtimeNodeGroup{"br1": {name: "br1", rootNamespaceBased: true}},
			)
			if err != nil {
				t.Fatalf("planApply() error = %v", err)
			}
			if _, added := plan.addedNodeSet["br1"]; added != tt.wantAdded {
				t.Fatalf("br1 added = %v, want %v", added, tt.wantAdded)
			}
			if len(plan.recreatedNodeSet) != 0 {
				t.Fatalf("recreated nodes = %v, want none", plan.recreatedNodeSet)
			}
		})
	}
}

func TestRestartApplyNodesRestartsLinkAffectedNodes(t *testing.T) {
	t.Parallel()

	ctrl := gomock.NewController(t)
	mockNode := clabmocksmocknodes.NewMockNode(ctrl)

	mockNode.EXPECT().Stop(gomock.Any()).Return(nil)
	mockNode.EXPECT().Start(gomock.Any()).Return(nil)
	mockNode.EXPECT().GetContainerStatus(gomock.Any()).Return(clabruntime.Running)
	mockNode.EXPECT().Config().Return(&clabtypes.NodeConfig{ShortName: "n1"}).AnyTimes()

	c := &CLab{
		Nodes: map[string]clabnodes.Node{
			"n1": mockNode,
		},
		timeout: time.Second,
	}

	if err := c.restartApplyNodes(context.Background(), map[string]struct{}{"n1": {}}); err != nil {
		t.Fatal(err)
	}
}

func TestRuntimeNodeGroupsDistributedComponents(t *testing.T) {
	t.Parallel()

	ctrl := gomock.NewController(t)
	mockRuntime := clabmocksmockruntime.NewMockContainerRuntime(ctrl)

	c := &CLab{
		Config: &Config{Name: "lab"},
		Runtimes: map[string]clabruntime.ContainerRuntime{
			clabruntimedocker.RuntimeName: mockRuntime,
		},
		globalRuntimeName: clabruntimedocker.RuntimeName,
	}

	mockRuntime.EXPECT().
		ListContainers(gomock.Any(), gomock.Any()).
		Return([]clabruntime.GenericContainer{
			{
				Names: []string{"clab-lab-sros-netns"},
				Labels: map[string]string{
					clabconstants.NodeName:     "sros-netns",
					clabconstants.RootNodeName: "sros",
					clabconstants.InternalNode: "true",
				},
			},
			{
				Names: []string{"clab-lab-sros-a"},
				Labels: map[string]string{
					clabconstants.NodeName:     "sros-a",
					clabconstants.RootNodeName: "sros",
				},
			},
			{
				Names: []string{"clab-lab-sros-1"},
				Labels: map[string]string{
					clabconstants.NodeName:     "sros-1",
					clabconstants.RootNodeName: "sros",
				},
			},
		}, nil)

	currentNodes, err := c.runtimeNodeGroups(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	group := currentNodes["sros"]
	if group == nil {
		t.Fatal("expected distributed components to be grouped under root node name")
	}
	if !group.distributed {
		t.Fatal("expected distributed group marker")
	}
	if got := len(group.containers); got != 3 {
		t.Fatalf("expected 2 components and their internal holder, got %d", got)
	}
	gomock.InOrder(
		mockRuntime.EXPECT().DeleteContainer(gomock.Any(), "clab-lab-sros-a").Return(nil),
		mockRuntime.EXPECT().DeleteContainer(gomock.Any(), "clab-lab-sros-1").Return(nil),
		mockRuntime.EXPECT().DeleteContainer(gomock.Any(), "clab-lab-sros-netns").Return(nil),
	)
	if err := c.deleteApplyNodes(context.Background(), &applyPlan{
		currentNodes:   currentNodes,
		deletedNodeSet: map[string]struct{}{"sros": {}},
	}); err != nil {
		t.Fatal(err)
	}
}

func TestRuntimeNodeGroupsDeletesSRLNetnsHolderLast(t *testing.T) {
	t.Parallel()

	ctrl := gomock.NewController(t)
	mockRuntime := clabmocksmockruntime.NewMockContainerRuntime(ctrl)

	c := &CLab{
		Config: &Config{Name: "lab"},
		Runtimes: map[string]clabruntime.ContainerRuntime{
			clabruntimedocker.RuntimeName: mockRuntime,
		},
		globalRuntimeName: clabruntimedocker.RuntimeName,
	}

	mockRuntime.EXPECT().
		ListContainers(gomock.Any(), gomock.Any()).
		Return([]clabruntime.GenericContainer{
			{
				Names: []string{"clab-lab-srl1"},
				Labels: map[string]string{
					clabconstants.NodeName: "srl1",
				},
			},
			{
				Names: []string{"clab-lab-srl1-netns"},
				Labels: map[string]string{
					clabconstants.NodeName:     "srl1-netns",
					clabconstants.RootNodeName: "srl1",
					clabconstants.InternalNode: "true",
				},
			},
		}, nil)

	currentNodes, err := c.runtimeNodeGroups(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	group := currentNodes["srl1"]
	if group == nil {
		t.Fatal("expected the netns holder to be grouped with its node")
	}
	if got := len(group.containers); got != 2 {
		t.Fatalf("expected the node and its internal holder, got %d", got)
	}
	gomock.InOrder(
		mockRuntime.EXPECT().DeleteContainer(gomock.Any(), "clab-lab-srl1").Return(nil),
		mockRuntime.EXPECT().DeleteContainer(gomock.Any(), "clab-lab-srl1-netns").Return(nil),
	)
	if err := c.deleteApplyNodes(context.Background(), &applyPlan{
		currentNodes:   currentNodes,
		deletedNodeSet: map[string]struct{}{"srl1": {}},
	}); err != nil {
		t.Fatal(err)
	}
}

func TestRuntimeNodeGroupsIncludesPreExistingNodes(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	ctrl := gomock.NewController(t)
	rt := clabmocksmockruntime.NewMockContainerRuntime(ctrl)
	node := clabmocksmocknodes.NewMockNode(ctrl)
	node.EXPECT().Config().Return(&clabtypes.NodeConfig{SkipUniquenessCheck: true})
	node.EXPECT().GetContainerStatus(ctx).Return(clabruntime.Running)
	rt.EXPECT().ListContainers(gomock.Any(), gomock.Any()).Return(nil, nil)

	c := &CLab{
		Config: &Config{Name: "lab"},
		Nodes:  map[string]clabnodes.Node{"external": node},
		Runtimes: map[string]clabruntime.ContainerRuntime{
			clabruntimedocker.RuntimeName: rt,
		},
		globalRuntimeName: clabruntimedocker.RuntimeName,
	}

	groups, err := c.runtimeNodeGroups(ctx)
	if err != nil {
		t.Fatal(err)
	}
	group := groups["external"]
	if group == nil || !group.external || len(group.containers) != 0 {
		t.Fatalf("unexpected external runtime group: %#v", group)
	}
}

func TestRuntimeNodeGroupsClassifiesRootNamespaceResourcesSeparately(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	ctrl := gomock.NewController(t)
	rt := clabmocksmockruntime.NewMockContainerRuntime(ctrl)
	node := clabmocksmocknodes.NewMockNode(ctrl)

	node.EXPECT().Config().Return(&clabtypes.NodeConfig{
		IsRootNamespaceBased: true,
	})
	rt.EXPECT().ListContainers(gomock.Any(), gomock.Any()).Return(nil, nil)

	c := &CLab{
		Config: &Config{Name: "lab"},
		Nodes:  map[string]clabnodes.Node{"bridge": node},
		Runtimes: map[string]clabruntime.ContainerRuntime{
			clabruntimedocker.RuntimeName: rt,
		},
		globalRuntimeName: clabruntimedocker.RuntimeName,
	}

	groups, err := c.runtimeNodeGroups(ctx)
	if err != nil {
		t.Fatal(err)
	}
	group := groups["bridge"]
	if group == nil || group.external || !group.rootNamespaceBased {
		t.Fatalf("unexpected root namespace runtime group: %#v", group)
	}
}

func TestNeedsInitialDeploy(t *testing.T) {
	t.Parallel()

	topoFile := filepath.Join(t.TempDir(), "lab.clab.yml")
	if err := os.WriteFile(topoFile, []byte("name: lab\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	topoPaths, err := clabtypes.NewTopoPaths(topoFile, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := topoPaths.SetLabDirByPrefix("lab"); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(topoPaths.TopologyLabDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	c := &CLab{TopoPaths: topoPaths}

	external := map[string]*runtimeNodeGroup{"external": {external: true}}

	initial, err := c.needsInitialDeploy(external)
	if err != nil || !initial {
		t.Fatalf("external nodes without state: initial = %v, error = %v", initial, err)
	}

	// A state file without a topology baseline (e.g. after a destroy that kept
	// the IPAM preferences) still means the lab is not deployed.
	if err := os.WriteFile(
		topoPaths.StateFile(),
		[]byte("ipam:\n  external:\n    ipv4: 192.0.2.5\n"),
		0o600,
	); err != nil {
		t.Fatal(err)
	}
	initial, err = c.needsInitialDeploy(external)
	if err != nil || !initial {
		t.Fatalf(
			"external nodes with state without topology: initial = %v, error = %v",
			initial,
			err,
		)
	}

	// A state file with the deployed topology baseline means the lab exists.
	if err := os.WriteFile(
		topoPaths.StateFile(),
		[]byte("topology:\n  nodes:\n    external:\n      kind: ext-container\n"),
		0o600,
	); err != nil {
		t.Fatal(err)
	}
	initial, err = c.needsInitialDeploy(external)
	if err != nil || initial {
		t.Fatalf("external nodes with deployed topology: initial = %v, error = %v", initial, err)
	}
}

func TestNeedsInitialDeployIgnoresRootNamespaceResources(t *testing.T) {
	t.Parallel()

	topoFile := filepath.Join(t.TempDir(), "lab.clab.yml")
	if err := os.WriteFile(topoFile, []byte("name: lab\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	topoPaths, err := clabtypes.NewTopoPaths(topoFile, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := topoPaths.SetLabDirByPrefix("lab"); err != nil {
		t.Fatal(err)
	}
	c := &CLab{TopoPaths: topoPaths}

	initial, err := c.needsInitialDeploy(map[string]*runtimeNodeGroup{
		"bridge": {rootNamespaceBased: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !initial {
		t.Fatal("expected root-namespace-only state without a state file to deploy initially")
	}
}

// newLabDirTestCLab returns a lab named "lab" with its lab directory, and a deployed
// topology in its state file when deployed is set.
func newLabDirTestCLab(t *testing.T, deployed bool) *CLab {
	t.Helper()

	dir := t.TempDir()

	topoFile := filepath.Join(dir, "lab.clab.yml")
	if err := os.WriteFile(topoFile, []byte("name: lab\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	topoPaths, err := clabtypes.NewTopoPaths(topoFile, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := topoPaths.SetLabDirByPrefix("lab"); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(topoPaths.TopologyLabDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	if deployed {
		if err := os.WriteFile(
			topoPaths.StateFile(),
			[]byte("topology:\n  nodes:\n    n1:\n      kind: linux\n"),
			0o600,
		); err != nil {
			t.Fatal(err)
		}
	}

	return &CLab{Config: &Config{Name: "lab"}, TopoPaths: topoPaths}
}

// otherLabDirTestPaths returns the lab directory and topology file of another lab named
// "lab". The lab directory is created when exists is set.
func otherLabDirTestPaths(t *testing.T, exists bool) (labDir, topoFile string) {
	t.Helper()

	dir := filepath.Join(t.TempDir(), "other")
	labDir = filepath.Join(dir, "clab-lab")
	if exists {
		if err := os.MkdirAll(labDir, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	return labDir, filepath.Join(dir, "lab.clab.yml")
}

func TestCheckRuntimeLabDir(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		deployed bool
		labels   func(t *testing.T, c *CLab) map[string]string
		wantErr  string
	}{
		{
			name: "same lab directory",
			labels: func(_ *testing.T, c *CLab) map[string]string {
				return map[string]string{
					clabconstants.NodeLabDir: c.TopoPaths.NodeDir("n1"),
				}
			},
		},
		{
			name: "same lab directory through a symlink",
			labels: func(t *testing.T, c *CLab) map[string]string {
				link := filepath.Join(t.TempDir(), "linked")
				if err := os.Symlink(c.TopoPaths.TopologyLabDir(), link); err != nil {
					t.Fatal(err)
				}

				return map[string]string{clabconstants.NodeLabDir: filepath.Join(link, "n1")}
			},
		},
		{
			name: "no lab directory label",
			labels: func(*testing.T, *CLab) map[string]string {
				return map[string]string{}
			},
		},
		{
			name:     "lab directory moved here",
			deployed: true,
			labels: func(t *testing.T, _ *CLab) map[string]string {
				otherDir, otherTopo := otherLabDirTestPaths(t, false)

				return map[string]string{
					clabconstants.NodeLabDir: filepath.Join(otherDir, "n1"),
					clabconstants.TopoFile:   otherTopo,
				}
			},
		},
		{
			name: "lab directory gone and nothing deployed here",
			labels: func(t *testing.T, _ *CLab) map[string]string {
				otherDir, otherTopo := otherLabDirTestPaths(t, false)

				return map[string]string{
					clabconstants.NodeLabDir: filepath.Join(otherDir, "n1"),
					clabconstants.TopoFile:   otherTopo,
				}
			},
			wantErr: `lab "lab" is already deployed from `,
		},
		{
			name:     "lab directory of another topology file",
			deployed: true,
			labels: func(t *testing.T, _ *CLab) map[string]string {
				otherDir, otherTopo := otherLabDirTestPaths(t, true)

				return map[string]string{
					clabconstants.NodeLabDir: filepath.Join(otherDir, "n1"),
					clabconstants.TopoFile:   otherTopo,
				}
			},
			wantErr: `lab "lab" is already deployed from `,
		},
		{
			name:     "another lab directory of the same topology file",
			deployed: true,
			labels: func(t *testing.T, c *CLab) map[string]string {
				otherDir, _ := otherLabDirTestPaths(t, true)

				return map[string]string{
					clabconstants.NodeLabDir: filepath.Join(otherDir, "n1"),
					clabconstants.TopoFile:   c.TopoPaths.TopologyFilenameAbsPath(),
				}
			},
			wantErr: `lab "lab" is already deployed from this topology file with lab directory `,
		},
		{
			name: "another lab directory of the same topology file through a symlink",
			labels: func(t *testing.T, c *CLab) map[string]string {
				otherDir, _ := otherLabDirTestPaths(t, true)

				link := filepath.Join(t.TempDir(), "linked.clab.yml")
				if err := os.Symlink(c.TopoPaths.TopologyFilenameAbsPath(), link); err != nil {
					t.Fatal(err)
				}

				return map[string]string{
					clabconstants.NodeLabDir: filepath.Join(otherDir, "n1"),
					clabconstants.TopoFile:   link,
				}
			},
			wantErr: `lab "lab" is already deployed from this topology file with lab directory `,
		},
		{
			name: "lab directory of another lab without a topology file label",
			labels: func(t *testing.T, _ *CLab) map[string]string {
				otherDir, _ := otherLabDirTestPaths(t, true)

				return map[string]string{clabconstants.NodeLabDir: filepath.Join(otherDir, "n1")}
			},
			wantErr: `lab "lab" is already deployed with lab directory `,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			c := newLabDirTestCLab(t, tt.deployed)

			err := c.checkRuntimeLabDir(map[string]*runtimeNodeGroup{
				"n1": {
					name: "n1",
					containers: []clabruntime.GenericContainer{
						{Labels: tt.labels(t, c)},
					},
				},
			})

			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("checkRuntimeLabDir() unexpected error: %v", err)
				}
				return
			}
			if err == nil || !strings.HasPrefix(err.Error(), tt.wantErr) {
				t.Fatalf("checkRuntimeLabDir() error = %v, want prefix %q", err, tt.wantErr)
			}

			// reconfigure is offered only for the lab's own topology file: it does not
			// replace the nodes that another topology file deployed.
			sameTopo := strings.Contains(tt.wantErr, "from this topology file")
			if got := strings.Contains(err.Error(), "--reconfigure"); got != sameTopo {
				t.Fatalf("checkRuntimeLabDir() error = %v, suggests reconfigure = %t, want %t",
					err, got, sameTopo)
			}
		})
	}
}

func TestCheckReconfigureLabDir(t *testing.T) {
	t.Parallel()

	const wantErr = `lab "lab" is already deployed from `

	// otherLabels returns the labels of a container deployed from another topology file
	// that uses the same lab name.
	otherLabels := func(t *testing.T, extra map[string]string) map[string]string {
		t.Helper()

		otherDir, otherTopo := otherLabDirTestPaths(t, true)

		labels := map[string]string{
			clabconstants.NodeLabDir: filepath.Join(otherDir, "n"),
			clabconstants.TopoFile:   otherTopo,
		}
		for k, v := range extra {
			labels[k] = v
		}

		return labels
	}

	tests := []struct {
		name     string
		deployed bool
		labels   func(t *testing.T, c *CLab) map[string]string
		wantErr  string
	}{
		{
			name: "no containers",
		},
		{
			name: "node of another lab directory outside the topology",
			labels: func(t *testing.T, _ *CLab) map[string]string {
				return otherLabels(t, map[string]string{clabconstants.NodeName: "x"})
			},
			wantErr: wantErr,
		},
		{
			name: "node of another lab directory replaced by the topology",
			labels: func(t *testing.T, _ *CLab) map[string]string {
				return otherLabels(t, map[string]string{clabconstants.NodeName: "n1"})
			},
		},
		{
			name: "node of this lab directory outside the topology",
			labels: func(_ *testing.T, c *CLab) map[string]string {
				return map[string]string{
					clabconstants.NodeName:   "x",
					clabconstants.NodeLabDir: c.TopoPaths.NodeDir("x"),
				}
			},
		},
		{
			name: "component of a distributed node outside the topology",
			labels: func(t *testing.T, _ *CLab) map[string]string {
				return otherLabels(t, map[string]string{
					clabconstants.NodeName:     "x-a",
					clabconstants.RootNodeName: "x",
				})
			},
			wantErr: wantErr,
		},
		{
			name: "component of a distributed node replaced by the topology",
			labels: func(t *testing.T, _ *CLab) map[string]string {
				return otherLabels(t, map[string]string{
					clabconstants.NodeName:     "n1-a",
					clabconstants.RootNodeName: "n1",
				})
			},
		},
		{
			name: "tool container of another lab directory",
			labels: func(t *testing.T, _ *CLab) map[string]string {
				return otherLabels(t, map[string]string{
					clabconstants.NodeName: "x",
					clabconstants.ToolType: "sshx",
				})
			},
		},
		{
			name:     "node outside the topology of a moved lab directory",
			deployed: true,
			labels: func(t *testing.T, _ *CLab) map[string]string {
				otherDir, otherTopo := otherLabDirTestPaths(t, false)

				return map[string]string{
					clabconstants.NodeName:   "x",
					clabconstants.NodeLabDir: filepath.Join(otherDir, "x"),
					clabconstants.TopoFile:   otherTopo,
				}
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			ctrl := gomock.NewController(t)
			mockRuntime := clabmocksmockruntime.NewMockContainerRuntime(ctrl)

			c := newLabDirTestCLab(t, tt.deployed)
			c.Nodes = map[string]clabnodes.Node{"n1": nil}
			c.Runtimes = map[string]clabruntime.ContainerRuntime{
				clabruntimedocker.RuntimeName: mockRuntime,
			}

			var containers []clabruntime.GenericContainer
			if tt.labels != nil {
				containers = append(containers, clabruntime.GenericContainer{
					Names:  []string{"clab-lab-n"},
					Labels: tt.labels(t, c),
				})
			}
			mockRuntime.EXPECT().ListContainers(gomock.Any(), gomock.Any()).Return(containers, nil)

			err := c.checkReconfigureLabDir(context.Background())

			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("checkReconfigureLabDir() unexpected error: %v", err)
				}
				return
			}
			if err == nil || !strings.HasPrefix(err.Error(), tt.wantErr) ||
				!strings.Contains(err.Error(), "--reconfigure does not replace them") {
				t.Fatalf("checkReconfigureLabDir() error = %v, want prefix %q", err, tt.wantErr)
			}
		})
	}
}

// A reconfigure of a lab that has nodes of another topology file outside the topology must
// fail before it destroys or creates anything.
func TestDeployReconfigureRefusesNodesOfAnotherLabDir(t *testing.T) {
	t.Parallel()

	ctrl := gomock.NewController(t)
	mockRuntime := clabmocksmockruntime.NewMockContainerRuntime(ctrl)

	c := newLabDirTestCLab(t, false)
	c.Nodes = map[string]clabnodes.Node{"n1": nil}
	c.Runtimes = map[string]clabruntime.ContainerRuntime{
		clabruntimedocker.RuntimeName: mockRuntime,
	}

	otherDir, otherTopo := otherLabDirTestPaths(t, true)

	// the listing is the only runtime call the mock accepts
	mockRuntime.EXPECT().
		ListContainers(gomock.Any(), gomock.Any()).
		Return([]clabruntime.GenericContainer{{
			Names: []string{"clab-lab-x"},
			Labels: map[string]string{
				clabconstants.NodeName:   "x",
				clabconstants.NodeLabDir: filepath.Join(otherDir, "x"),
				clabconstants.TopoFile:   otherTopo,
			},
		}}, nil)

	_, err := c.Deploy(context.Background(), &DeployOptions{reconfigure: true})
	if err == nil || !strings.Contains(err.Error(), "--reconfigure does not replace them") {
		t.Fatalf("Deploy() error = %v, want the lab directory error", err)
	}
	if _, statErr := os.Stat(c.TopoPaths.TopologyLabDir()); statErr != nil {
		t.Fatalf("lab directory must be left in place: %v", statErr)
	}
}

func TestCheckReconfigureLabDirSkipsLabRuntime(t *testing.T) {
	t.Parallel()

	// no container runtime is set: a listing attempt would fail the test
	c := newLabDirTestCLab(t, false)
	c.LabRuntime = &recordingDeployLabRuntime{}

	if err := c.checkReconfigureLabDir(context.Background()); err != nil {
		t.Fatalf("checkReconfigureLabDir() unexpected error: %v", err)
	}
}

func TestSetMgmtBridgeFromRuntime(t *testing.T) {
	t.Parallel()

	c := &CLab{
		Config: &Config{Mgmt: &clabtypes.MgmtNet{}},
	}

	err := c.setMgmtBridgeFromRuntime(map[string]*runtimeNodeGroup{
		"l1": {
			containers: []clabruntime.GenericContainer{
				{
					Labels: map[string]string{
						clabconstants.NodeMgmtNetBr: "br-test",
					},
				},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	if c.Config.Mgmt.Bridge != "br-test" {
		t.Fatalf("expected bridge from runtime labels, got %q", c.Config.Mgmt.Bridge)
	}
}

func TestSetMgmtBridgeFromRuntimeIgnoresDroppedNetworks(t *testing.T) {
	t.Parallel()

	c := &CLab{
		Config: &Config{Mgmt: &clabtypes.MgmtNet{Network: "clab-lab-main"}},
	}

	err := c.setMgmtBridgeFromRuntime(map[string]*runtimeNodeGroup{
		"l1": {
			containers: []clabruntime.GenericContainer{
				{
					NetworkName: "clab-lab-main",
					Labels:      map[string]string{clabconstants.NodeMgmtNetBr: "br-main"},
				},
				{
					// a node still attached to a network dropped from the
					// mgmt list must not contribute its bridge
					NetworkName: "clab-lab-oob",
					Labels:      map[string]string{clabconstants.NodeMgmtNetBr: "br-oob"},
				},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	if c.Config.Mgmt.Bridge != "br-main" {
		t.Fatalf("expected the default network bridge, got %q", c.Config.Mgmt.Bridge)
	}
}

func TestRuntimeContainerSortsSrosComponentsInDeploymentOrder(t *testing.T) {
	t.Parallel()

	containers := []clabruntime.GenericContainer{
		{Labels: map[string]string{clabconstants.NodeName: "sros-a"}},
		{Labels: map[string]string{clabconstants.NodeName: "sros-b"}},
		{Labels: map[string]string{clabconstants.NodeName: "sros-1"}},
	}

	sort.Slice(containers, func(i, j int) bool {
		return runtimeContainerLess(containers[i], containers[j])
	})

	got := []string{
		runtimeContainerNodeName(containers[0]),
		runtimeContainerNodeName(containers[1]),
		runtimeContainerNodeName(containers[2]),
	}
	want := []string{"sros-1", "sros-b", "sros-a"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("unexpected component order %v, want %v", got, want)
	}
}

func TestApplyPlanLinkNeedsDeployDetectsVxlanParameterChange(t *testing.T) {
	t.Parallel()

	n1 := &applyFakeLinkNode{name: "n1"}
	raw := &clablinks.LinkVxlanRaw{
		LinkType: clablinks.LinkTypeVxlan,
		Remote:   "192.0.2.1",
		VNI:      100,
		DstPort:  14788,
		// set explicitly to skip the host route lookup for the remote address
		ParentInterface: "eth0",
		Endpoint:        clablinks.EndpointRaw{Node: "n1", Iface: "eth1"},
	}
	link, err := raw.Resolve(&clablinks.ResolveParams{
		Nodes: map[string]clablinks.Node{
			"n1":   n1,
			"host": &applyFakeLinkNode{name: "host"},
		},
	})
	if err != nil {
		t.Fatalf("Resolve() error = %v", err)
	}

	key := applyEndpointKey{node: "n1", iface: "eth1"}
	deployed := clablinks.VxlanParams{
		VNI:     100,
		Remote:  net.IPv4(192, 0, 2, 1).To4(),
		DstPort: 14788,
	}

	tests := map[string]struct {
		live *clablinks.VxlanParams
		want bool
	}{
		"parameters match": {live: &deployed},
		"vni changed": {
			live: &clablinks.VxlanParams{VNI: 200, Remote: deployed.Remote, DstPort: 14788},
			want: true,
		},
		"remote changed": {
			live: &clablinks.VxlanParams{
				VNI:     100,
				Remote:  net.IPv4(192, 0, 2, 9).To4(),
				DstPort: 14788,
			},
			want: true,
		},
		"destination port changed": {
			live: &clablinks.VxlanParams{VNI: 100, Remote: deployed.Remote, DstPort: 4789},
			want: true,
		},
		"interface is not a vxlan": {want: true},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			plan := newApplyPlan(nil, nil)
			plan.liveEndpointSet = map[applyEndpointKey]struct{}{key: {}}
			plan.liveEndpointInfo = map[applyEndpointKey]clablinks.OwnedInterface{
				key: {Name: "eth1", Index: 11, Type: "vxlan", Vxlan: tt.live},
			}

			if got := plan.linkNeedsDeploy(link); got != tt.want {
				t.Fatalf("linkNeedsDeploy() = %t, want %t", got, tt.want)
			}
		})
	}
}

func TestPlanDeletedEndpointsRemovesRecordedHostEndpoints(t *testing.T) {
	t.Parallel()

	// l1:eth1 stays in the topology; the vxlan-stitch link of the removed node l3
	// and the plain veth endpoint l1:eth9 do not
	state := &LabState{Endpoints: []StateEndpoint{
		{Node: "l1", Interface: "eth1"},
		{Node: "l1", Interface: "eth9"},
		{Node: "l3", Interface: "eth1"},
		{Node: "host", Interface: "ve-l3_eth1"},
		{Node: "host", Interface: "vx-l3_eth1"},
	}}
	plan := newApplyPlan(nil, state)
	plan.desiredEndpointSet = map[applyEndpointKey]struct{}{
		{node: "l1", iface: "eth1"}: {},
	}
	plan.liveEndpointSet = map[applyEndpointKey]struct{}{
		{node: "l1", iface: "eth1"}:         {},
		{node: "l1", iface: "eth9"}:         {},
		{node: "host", iface: "ve-l3_eth1"}: {},
		{node: "host", iface: "vx-l3_eth1"}: {},
	}
	plan.endpointNodes = map[string]clablinks.Node{
		"l1": &applyFakeLinkNode{name: "l1"},
	}

	if got, want := sortedStringSet(endpointNames(plan.knownEndpointSet(), "host")),
		[]string{"ve-l3_eth1", "vx-l3_eth1"}; !slices.Equal(got, want) {
		t.Fatalf("known host endpoint names = %v, want %v", got, want)
	}

	c := &CLab{}
	c.planDeletedEndpoints(context.Background(), plan)

	want := []string{"host:ve-l3_eth1", "host:vx-l3_eth1", "l1:eth9"}
	if got := applyDeletedEndpointNames(plan.staleEndpoints); !slices.Equal(got, want) {
		t.Fatalf("deleted endpoints = %v, want %v", got, want)
	}
}

func TestPlanDeletedEndpointsGuessesUnrecordedHostEndpoints(t *testing.T) {
	t.Parallel()

	// l1:eth9 and its ve- interface were left by a failed apply, so the state
	// file records neither; vx-l1_eth9 is recorded and planned from discovery
	plan := newApplyPlan(nil, &LabState{Endpoints: []StateEndpoint{
		{Node: "l1", Interface: "eth1"},
		{Node: "host", Interface: "vx-l1_eth9"},
	}})
	plan.liveEndpointSet = map[applyEndpointKey]struct{}{
		{node: "l1", iface: "eth9"}: {},
	}
	l1 := &applyFakeLinkNode{name: "l1"}
	plan.endpointNodes = map[string]clablinks.Node{"l1": l1}

	ctrl := gomock.NewController(t)
	node := clabmocksmocknodes.NewMockNode(ctrl)
	node.EXPECT().Config().Return(&clabtypes.NodeConfig{}).AnyTimes()
	node.EXPECT().GetShortName().Return("l1").AnyTimes()

	c := &CLab{Nodes: map[string]clabnodes.Node{"l1": node}}
	plan.currentNodes = map[string]*runtimeNodeGroup{"l1": {external: true}}
	c.planDeletedEndpoints(context.Background(), plan)

	var got []string
	for _, ref := range plan.staleEndpoints {
		if ref.bestEffort {
			got = append(got, ref.key.String())
		}
	}
	if want := []string{"host:ve-l1_eth9"}; !slices.Equal(got, want) {
		t.Fatalf("guessed host endpoints = %v, want %v", got, want)
	}
}
