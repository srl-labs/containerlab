package core

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	clabconstants "github.com/srl-labs/containerlab/constants"
	clablinks "github.com/srl-labs/containerlab/links"
	clabmocksmocknodes "github.com/srl-labs/containerlab/mocks/mocknodes"
	clabmocksmockruntime "github.com/srl-labs/containerlab/mocks/mockruntime"
	clabnodes "github.com/srl-labs/containerlab/nodes"
	clabruntime "github.com/srl-labs/containerlab/runtime"
	clabtypes "github.com/srl-labs/containerlab/types"
	"go.uber.org/mock/gomock"
)

// captureReleasedBridges records the host bridges released during the test as
// lab/bridge:node=port+port, with the bridge nodes of the lab and the ports recorded for them.
func captureReleasedBridges(t *testing.T) *[]string {
	t.Helper()

	orig := releaseHostBridge
	var released []string
	releaseHostBridge = func(
		_ context.Context, name, lab string, nodePorts map[string][]string,
	) error {
		nodes := make([]string, 0, len(nodePorts))
		for _, node := range slices.Sorted(maps.Keys(nodePorts)) {
			nodes = append(nodes, node+"="+strings.Join(nodePorts[node], "+"))
		}
		released = append(released, lab+"/"+name+":"+strings.Join(nodes, ","))
		return nil
	}
	t.Cleanup(func() { releaseHostBridge = orig })

	return &released
}

// captureReleasedOVSBridges records the Open vSwitch bridges that are released, each with the
// ports of the lab.
func captureReleasedOVSBridges(t *testing.T) *[]string {
	t.Helper()

	orig := releaseOVSBridge
	var released []string
	releaseOVSBridge = func(_ context.Context, name, lab string, ports []string) error {
		released = append(released, lab+"/"+name+"="+strings.Join(ports, "+"))
		return nil
	}
	t.Cleanup(func() { releaseOVSBridge = orig })

	return &released
}

// writeBridgeLab writes the topology of lab with a host bridge and a bridge in the namespace of
// n1, and a lab state whose deployed topology had another host bridge and a link between the two
// host bridges.
func writeBridgeLab(t *testing.T, lab string) (topo, labDir string) {
	t.Helper()

	topoDir := t.TempDir()
	topo = filepath.Join(topoDir, lab+".clab.yml")
	definition := fmt.Sprintf(`name: %s
topology:
  nodes:
    n1:
      kind: linux
      image: alpine:3
    br-topo:
      kind: bridge
    br-ns|n1:
      kind: bridge
      network-mode: container:n1
  links:
    - endpoints: ["n1:eth1", "br-topo:p1"]
    - endpoints: ["n1:eth2", "br-ns|n1:p2"]
`, lab)
	if err := os.WriteFile(topo, []byte(definition), 0o644); err != nil {
		t.Fatal(err)
	}

	labDir = filepath.Join(topoDir, "clab-"+lab)
	if err := os.MkdirAll(labDir, 0o755); err != nil {
		t.Fatal(err)
	}
	const state = `topology:
  nodes:
    n1:
      kind: linux
      image: alpine:3
    br-old:
      kind: bridge
    br-topo:
      kind: bridge
  links:
    - endpoints: ["br-old:old-p", "br-topo:topo-p"]
`
	if err := os.WriteFile(
		filepath.Join(labDir, ".state.clab.yaml"), []byte(state), 0o644,
	); err != nil {
		t.Fatal(err)
	}

	return topo, labDir
}

func destroyBridgeLab(
	t *testing.T,
	lab string,
	withContainers bool,
	opts ...DestroyOption,
) []string {
	t.Helper()

	return destroyBridgeLabContainers(t, lab, withContainers, false, opts...)
}

// destroyBridgeLabContainers destroys lab, whose containers are still listed after the destroy
// when containersRemain is set, as for a destroy that leaves some nodes of the lab running.
func destroyBridgeLabContainers(
	t *testing.T,
	lab string,
	withContainers, containersRemain bool,
	opts ...DestroyOption,
) []string {
	t.Helper()

	topo, labDir := writeBridgeLab(t, lab)

	return destroyWrittenBridgeLab(t, lab, topo, labDir, withContainers, containersRemain, opts...)
}

// destroyWrittenBridgeLab destroys the lab that writeBridgeLab wrote to topo and labDir and
// returns the bridges it released.
func destroyWrittenBridgeLab(
	t *testing.T,
	lab, topo, labDir string,
	withContainers, containersRemain bool,
	opts ...DestroyOption,
) []string {
	t.Helper()
	registerDestroyTestRuntime()
	withTestHostsFiles(t, t.TempDir())
	released := captureReleasedBridges(t)

	behavior := &destroyTestBehavior{
		listEmptyAfterFirst: true,
		labContainersRemain: containersRemain,
	}
	if withContainers {
		behavior.containers = []clabruntime.GenericContainer{{
			Names: []string{"clab-" + lab + "-n1"},
			Labels: map[string]string{
				clabconstants.TopoFile:   topo,
				clabconstants.NodeLabDir: filepath.Join(labDir, "n1"),
			},
		}}
	}
	setDestroyTestBehavior(t, behavior)

	c, err := NewContainerLab(
		WithTimeout(time.Minute),
		WithTopoPath(topo, nil),
		WithRuntime("destroytest", &clabruntime.RuntimeConfig{}),
		WithSkippedBindsPathsCheck(),
	)
	if err != nil {
		t.Fatal(err)
	}

	opts = append(opts, WithDestroyMaxWorkers(1))
	if err := c.Destroy(context.Background(), opts...); err != nil {
		t.Fatalf("destroy failed: %v", err)
	}

	return *released
}

func TestDestroyReleasesHostBridgesOfTopologyAndState(t *testing.T) {
	got := destroyBridgeLab(t, "brdel", true)
	if want := []string{
		"brdel/br-old:br-old=old-p",
		"brdel/br-topo:br-topo=topo-p",
	}; !slices.Equal(
		got,
		want,
	) {
		t.Fatalf("released bridges = %v, want %v", got, want)
	}
}

// captureLabUsesBridge sets whether the host bridges record the lab as a user.
func captureLabUsesBridge(t *testing.T, uses bool) {
	t.Helper()

	orig := labUsesBridge
	labUsesBridge = func(string, string) (bool, error) { return uses, nil }
	t.Cleanup(func() { labUsesBridge = orig })
}

// A lab without a deployed topology in its state, such as one an earlier release deployed, has
// deployed the ports of its topology when its bridge records the lab as a user.
func TestDestroyLabWithoutStateReleasesThePortsOfItsTopology(t *testing.T) {
	captureLabUsesBridge(t, true)
	topo, labDir := writeBridgeLab(t, "brnostate")
	if err := os.Remove(filepath.Join(labDir, ".state.clab.yaml")); err != nil {
		t.Fatal(err)
	}

	got := destroyWrittenBridgeLab(t, "brnostate", topo, labDir, true, false)
	if want := []string{"brnostate/br-topo:br-topo=p1"}; !slices.Equal(got, want) {
		t.Fatalf("released bridges = %v, want %v", got, want)
	}
}

// A lab without a deployed topology whose bridge does not record it as a user may never have
// been deployed: the ports of its topology may belong to another lab.
func TestDestroyLabWithoutStateOrBridgeUserRecordsNoPorts(t *testing.T) {
	captureLabUsesBridge(t, false)
	topo, labDir := writeBridgeLab(t, "brnever")
	if err := os.Remove(filepath.Join(labDir, ".state.clab.yaml")); err != nil {
		t.Fatal(err)
	}

	got := destroyWrittenBridgeLab(t, "brnever", topo, labDir, false, false)
	if want := []string{"brnever/br-topo:br-topo="}; !slices.Equal(got, want) {
		t.Fatalf("released bridges = %v, want %v", got, want)
	}
}

// The Open vSwitch bridges of the deployed topology are released with the ports the lab deployed
// for them, also when they left the topology since.
func TestDestroyReleasesOVSBridgesOfTheDeployedTopology(t *testing.T) {
	released := captureReleasedOVSBridges(t)

	topo, labDir := writeBridgeLab(t, "brovs")
	const state = `topology:
  nodes:
    n1:
      kind: linux
      image: alpine:3
    ovs-old:
      kind: ovs-bridge
    br-topo:
      kind: bridge
  links:
    - endpoints: ["n1:eth3", "ovs-old:ovs-p2"]
    - endpoints: ["ovs-old:ovs-p1", "br-topo:topo-p"]
`
	if err := os.WriteFile(
		filepath.Join(labDir, ".state.clab.yaml"), []byte(state), 0o644,
	); err != nil {
		t.Fatal(err)
	}

	destroyWrittenBridgeLab(t, "brovs", topo, labDir, true, false)
	if want := []string{"brovs/ovs-old=ovs-p1+ovs-p2"}; !slices.Equal(*released, want) {
		t.Fatalf("released OVS bridges = %v, want %v", *released, want)
	}
}

func TestDestroyLabWithoutContainersReleasesHostBridges(t *testing.T) {
	got := destroyBridgeLab(t, "brempty", false)
	if want := []string{
		"brempty/br-old:br-old=old-p",
		"brempty/br-topo:br-topo=topo-p",
	}; !slices.Equal(
		got,
		want,
	) {
		t.Fatalf("released bridges = %v, want %v", got, want)
	}
}

func TestDestroyAllReleasesHostBridgesOfEveryLab(t *testing.T) {
	registerDestroyTestRuntime()
	withTestHostsFiles(t, t.TempDir())
	released := captureReleasedBridges(t)

	behavior := &destroyTestBehavior{listEmptyAfterFirst: true}
	for _, lab := range []string{"alla", "allb"} {
		topo, labDir := writeBridgeLab(t, lab)
		behavior.containers = append(behavior.containers, clabruntime.GenericContainer{
			Names: []string{"clab-" + lab + "-n1"},
			Labels: map[string]string{
				clabconstants.TopoFile:   topo,
				clabconstants.NodeLabDir: filepath.Join(labDir, "n1"),
			},
		})
	}
	setDestroyTestBehavior(t, behavior)

	c, err := NewContainerLab(
		WithTimeout(time.Minute),
		WithRuntime("destroytest", &clabruntime.RuntimeConfig{}),
		WithSkippedBindsPathsCheck(),
	)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Destroy(
		context.Background(), WithDestroyAll(), WithDestroyMaxWorkers(1),
	); err != nil {
		t.Fatalf("destroy failed: %v", err)
	}

	slices.Sort(*released)
	want := []string{
		"alla/br-old:br-old=old-p",
		"alla/br-topo:br-topo=topo-p",
		"allb/br-old:br-old=old-p",
		"allb/br-topo:br-topo=topo-p",
	}
	if !slices.Equal(*released, want) {
		t.Fatalf("released bridges = %v, want %v", *released, want)
	}
}

func TestFilteredDestroyKeepsHostBridges(t *testing.T) {
	got := destroyBridgeLabContainers(
		t, "brflt", true, true, WithDestroyNodeFilter([]string{"n1"}),
	)
	if len(got) != 0 {
		t.Fatalf("released bridges = %v, want none", got)
	}
}

func TestFilteredDestroyOfTheLastContainersReleasesHostBridges(t *testing.T) {
	got := destroyBridgeLab(t, "brlast", true, WithDestroyNodeFilter([]string{"n1"}))
	if want := []string{
		"brlast/br-old:br-old=old-p",
		"brlast/br-topo:br-topo=topo-p",
	}; !slices.Equal(
		got,
		want,
	) {
		t.Fatalf("released bridges = %v, want %v", got, want)
	}
}

// missingBridgeMockNode is a bridge node whose bridge does not exist.
type missingBridgeMockNode struct {
	*clabmocksmocknodes.MockNode
}

func (missingBridgeMockNode) BridgeExists(context.Context) (bool, error) {
	return false, nil
}

func TestPlanApplyCreatesMissingBridge(t *testing.T) {
	t.Parallel()

	paths := &clabtypes.TopoPaths{}
	if err := paths.SetLabDir(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	topo := clabtypes.NewTopology()
	topo.Nodes["br1"] = &clabtypes.NodeDefinition{Kind: "bridge"}
	if err := (&CLab{
		Config:    &Config{Topology: topo},
		TopoPaths: paths,
	}).WriteState(context.Background()); err != nil {
		t.Fatal(err)
	}

	br := clabmocksmocknodes.NewMockNode(gomock.NewController(t))
	br.EXPECT().Config().Return(&clabtypes.NodeConfig{
		ShortName:            "br1",
		Kind:                 "bridge",
		IsRootNamespaceBased: true,
	}).AnyTimes()
	br.EXPECT().GetShortName().Return("br1").AnyTimes()
	br.EXPECT().ExecFunction(gomock.Any(), gomock.Any()).Return(nil).AnyTimes()

	c := &CLab{
		Config:    &Config{Topology: topo},
		TopoPaths: paths,
		Nodes:     map[string]clabnodes.Node{"br1": missingBridgeMockNode{br}},
		Links:     map[int]clablinks.Link{},
	}
	plan, err := c.planApply(
		context.Background(),
		map[string]*runtimeNodeGroup{"br1": {name: "br1", rootNamespaceBased: true}},
	)
	if err != nil {
		t.Fatalf("planApply() error = %v", err)
	}
	if _, added := plan.addedNodeSet["br1"]; !added {
		t.Fatal("expected the bridge that does not exist to be created")
	}
}

func TestRuntimeNodeGroupsTracksBridgesInContainerNamespaces(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	ctrl := gomock.NewController(t)
	rt := clabmocksmockruntime.NewMockContainerRuntime(ctrl)
	rt.EXPECT().ListContainers(gomock.Any(), gomock.Any()).Return(
		[]clabruntime.GenericContainer{{
			Names:  []string{"clab-lab-holder"},
			Labels: map[string]string{clabconstants.NodeName: "holder"},
		}},
		nil,
	)

	nodeWithConfig := func(cfg *clabtypes.NodeConfig) *clabmocksmocknodes.MockNode {
		node := clabmocksmocknodes.NewMockNode(ctrl)
		node.EXPECT().Config().Return(cfg).AnyTimes()
		return node
	}
	// an external container hosts a bridge too
	external := nodeWithConfig(&clabtypes.NodeConfig{SkipUniquenessCheck: true})
	external.EXPECT().GetContainerStatus(ctx).Return(clabruntime.Running).AnyTimes()
	c := &CLab{
		Config: &Config{Name: "lab"},
		Nodes: map[string]clabnodes.Node{
			"holder":   nodeWithConfig(&clabtypes.NodeConfig{ShortName: "holder"}),
			"external": external,
			"br|holder": nodeWithConfig(&clabtypes.NodeConfig{
				Kind:        "bridge",
				NetworkMode: "container:holder",
			}),
			"br|external": nodeWithConfig(&clabtypes.NodeConfig{
				Kind:        "bridge",
				NetworkMode: "container:external",
			}),
			"br|missing": nodeWithConfig(&clabtypes.NodeConfig{
				Kind:        "bridge",
				NetworkMode: "container:missing",
			}),
		},
		Runtimes:          map[string]clabruntime.ContainerRuntime{"docker": rt},
		globalRuntimeName: "docker",
	}

	groups, err := c.runtimeNodeGroups(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"br|holder", "br|external"} {
		if group := groups[name]; group == nil || !group.namespaced {
			t.Fatalf("%s: got group %#v, want a namespaced group", name, group)
		}
	}
	if group := groups["br|missing"]; group != nil {
		t.Fatalf("bridge in a missing container: got group %#v, want none", group)
	}
}

type applyFakeBridgeNSLinkNode struct {
	applyFakeLinkNode
}

func (*applyFakeBridgeNSLinkNode) GetLinkEndpointType() clablinks.LinkEndpointType {
	return clablinks.LinkEndpointTypeBridgeNS
}

func TestBridgeMasterMismatchChecksBridgesInContainerNamespaces(t *testing.T) {
	t.Parallel()

	node := &applyFakeBridgeNSLinkNode{applyFakeLinkNode{name: "br01|bp1"}}
	ep := clablinks.NewEndpointBridge(clablinks.NewEndpointGeneric(node, "c1eth1", nil), false)

	plan := newApplyPlan(nil, nil)
	if plan.bridgeMasterMismatch(ep, clablinks.OwnedInterface{MasterName: "br01"}) {
		t.Fatal("did not expect a port attached to its bridge to mismatch")
	}
	if !plan.bridgeMasterMismatch(ep, clablinks.OwnedInterface{}) {
		t.Fatal("expected a detached port to mismatch")
	}
}

// applyFakeOVSLinkNode is a bridge node that knows its ports, as an Open vSwitch bridge does.
type applyFakeOVSLinkNode struct {
	applyFakeLinkNode
	ports []string
	err   error
	calls int
}

func (*applyFakeOVSLinkNode) GetLinkEndpointType() clablinks.LinkEndpointType {
	return clablinks.LinkEndpointTypeBridge
}

func (n *applyFakeOVSLinkNode) BridgePorts() ([]string, error) {
	n.calls++
	if n.err != nil {
		return nil, n.err
	}

	return n.ports, nil
}

// The master of a port of an Open vSwitch bridge is the datapath device of all of these bridges,
// so the node is asked for its ports.
func TestBridgeMasterMismatchAsksTheBridgesThatKnowTheirPorts(t *testing.T) {
	t.Parallel()

	node := &applyFakeOVSLinkNode{
		applyFakeLinkNode: applyFakeLinkNode{name: "ovs1"},
		ports:             []string{"p1"},
	}
	ep := clablinks.NewEndpointBridge(clablinks.NewEndpointGeneric(node, "p1", nil), false)
	datapath := "ovs-system"

	plan := newApplyPlan(nil, nil)
	if plan.bridgeMasterMismatch(ep, clablinks.OwnedInterface{Name: "p1", MasterName: datapath}) {
		t.Fatal("did not expect a port of the bridge to mismatch")
	}
	if !plan.bridgeMasterMismatch(ep, clablinks.OwnedInterface{Name: "p2", MasterName: datapath}) {
		t.Fatal("expected an interface that is no port of the bridge to mismatch")
	}
	if node.calls != 1 {
		t.Fatalf("listed the ports of the bridge %d times, want once per plan", node.calls)
	}

	node.err = errors.New("no answer")
	plan = newApplyPlan(nil, nil)
	if !plan.bridgeMasterMismatch(ep, clablinks.OwnedInterface{Name: "p1", MasterName: datapath}) {
		t.Fatal("expected a port that can't be looked up to mismatch")
	}
}

// Apply releases the bridges that left the topology with the ports the lab deployed for them.
func TestReleaseRemovedBridgesPassesThePortsOfTheDeployedTopology(t *testing.T) {
	hostBridges := captureReleasedBridges(t)
	ovsBridges := captureReleasedOVSBridges(t)

	deployed := clabtypes.NewTopology()
	deployed.Nodes["br-host"] = &clabtypes.NodeDefinition{Kind: "bridge"}
	deployed.Nodes["ovs-gone"] = &clabtypes.NodeDefinition{Kind: "ovs-bridge"}
	deployed.Links = []*clablinks.LinkDefinition{
		{Link: &clablinks.LinkVEthRaw{Endpoints: []*clablinks.EndpointRaw{
			clablinks.NewEndpointRaw("br-host", "h-p1", ""),
			clablinks.NewEndpointRaw("ovs-gone", "o-p1", ""),
		}}},
	}

	c := &CLab{
		Config: &Config{Name: "brapply", Topology: clabtypes.NewTopology()},
		Nodes:  map[string]clabnodes.Node{},
	}
	plan := &applyPlan{
		state:          &LabState{Topology: deployed},
		removedBridges: map[string]string{"br-host": "", "ovs-gone": ""},
	}
	c.releaseRemovedBridges(context.Background(), plan)

	if want := []string{"brapply/br-host:br-host=h-p1"}; !slices.Equal(*hostBridges, want) {
		t.Fatalf("released bridges = %v, want %v", *hostBridges, want)
	}
	if want := []string{"brapply/ovs-gone=o-p1"}; !slices.Equal(*ovsBridges, want) {
		t.Fatalf("released OVS bridges = %v, want %v", *ovsBridges, want)
	}
}

// A removed bridge node keeps its bridge when another node of the topology still uses it, as
// for a node renamed to share the bridge, and its release does not stop the other releases.
func TestReleaseRemovedBridgesKeepsBridgesOfDesiredNodes(t *testing.T) {
	hostBridges := captureReleasedBridges(t)

	deployed := clabtypes.NewTopology()
	deployed.Nodes["br1|a"] = &clabtypes.NodeDefinition{Kind: "bridge"}
	deployed.Nodes["br2"] = &clabtypes.NodeDefinition{Kind: "bridge"}

	kept := &clabtypes.NodeConfig{
		ShortName: "br1|b", Kind: "bridge", IsRootNamespaceBased: true,
	}
	ctrl := gomock.NewController(t)
	node := clabmocksmocknodes.NewMockNode(ctrl)
	node.EXPECT().Config().Return(kept).AnyTimes()

	c := &CLab{
		Config: &Config{Name: "brkeep", Topology: clabtypes.NewTopology()},
		Nodes:  map[string]clabnodes.Node{"br1|b": node},
	}
	plan := &applyPlan{
		state:          &LabState{Topology: deployed},
		removedBridges: map[string]string{"br1|a": "", "br2": ""},
	}
	c.releaseRemovedBridges(context.Background(), plan)

	if want := []string{"brkeep/br2:br2="}; !slices.Equal(*hostBridges, want) {
		t.Fatalf("released bridges = %v, want %v", *hostBridges, want)
	}
}

// A bridge that fails to release is logged, the other removed bridges are still released.
func TestReleaseRemovedBridgesContinuesAfterAFailure(t *testing.T) {
	ovsBridges := captureReleasedOVSBridges(t)
	orig := releaseHostBridge
	releaseHostBridge = func(context.Context, string, string, map[string][]string) error {
		return errors.New("lock timeout")
	}
	t.Cleanup(func() { releaseHostBridge = orig })

	deployed := clabtypes.NewTopology()
	deployed.Nodes["br-a"] = &clabtypes.NodeDefinition{Kind: "bridge"}
	deployed.Nodes["ovs-b"] = &clabtypes.NodeDefinition{Kind: "ovs-bridge"}

	c := &CLab{
		Config: &Config{Name: "brfail", Topology: clabtypes.NewTopology()},
		Nodes:  map[string]clabnodes.Node{},
	}
	plan := &applyPlan{
		state:          &LabState{Topology: deployed},
		removedBridges: map[string]string{"br-a": "", "ovs-b": ""},
	}
	c.releaseRemovedBridges(context.Background(), plan)

	if want := []string{"brfail/ovs-b="}; !slices.Equal(*ovsBridges, want) {
		t.Fatalf("released OVS bridges = %v, want %v", *ovsBridges, want)
	}
}

func TestPlanApplyReportsRemovedBridges(t *testing.T) {
	t.Parallel()

	paths := &clabtypes.TopoPaths{}
	if err := paths.SetLabDir(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	deployed := clabtypes.NewTopology()
	deployed.Nodes["br-host"] = &clabtypes.NodeDefinition{Kind: "bridge"}
	deployed.Nodes["br-ns|holder"] = &clabtypes.NodeDefinition{
		Kind:        "bridge",
		NetworkMode: "container:holder",
	}
	if err := (&CLab{
		Config:    &Config{Topology: deployed},
		TopoPaths: paths,
	}).WriteState(context.Background()); err != nil {
		t.Fatal(err)
	}

	c := &CLab{
		Config:    &Config{Topology: clabtypes.NewTopology()},
		TopoPaths: paths,
		Nodes:     map[string]clabnodes.Node{},
		Links:     map[int]clablinks.Link{},
	}
	plan, err := c.planApply(context.Background(), map[string]*runtimeNodeGroup{})
	if err != nil {
		t.Fatalf("planApply() error = %v", err)
	}

	want := map[string]string{"br-host": "", "br-ns|holder": "container:holder"}
	if len(plan.removedBridges) != len(want) {
		t.Fatalf("removed bridges = %v, want %v", plan.removedBridges, want)
	}
	for name, mode := range want {
		if plan.removedBridges[name] != mode {
			t.Fatalf("removed bridges = %v, want %v", plan.removedBridges, want)
		}
	}
	if plan.empty() {
		t.Fatal("expected a plan that removes bridges not to be empty")
	}
	result := applyResultFromPlan(plan)
	if got := result.DeletedNodes; !slices.Equal(got, []string{"br-host", "br-ns|holder"}) {
		t.Fatalf("deleted nodes = %v, want the removed bridges", got)
	}
}
