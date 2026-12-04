package core

import (
	"context"
	"fmt"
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

// captureReleasedBridges records the host bridges released during the test as lab/bridge.
func captureReleasedBridges(t *testing.T) *[]string {
	t.Helper()

	orig := releaseHostBridge
	var released []string
	releaseHostBridge = func(_ context.Context, name, lab string, nodeNames []string) error {
		released = append(released, lab+"/"+name+":"+strings.Join(nodeNames, ","))
		return nil
	}
	t.Cleanup(func() { releaseHostBridge = orig })

	return &released
}

// writeBridgeLab writes the topology of lab with a host bridge and a bridge in the namespace of
// n1, and a lab state whose deployed topology had another host bridge.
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
	registerDestroyTestRuntime()
	withTestHostsFiles(t, t.TempDir())
	released := captureReleasedBridges(t)

	topo, labDir := writeBridgeLab(t, lab)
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
	if want := []string{"brdel/br-old:br-old", "brdel/br-topo:br-topo"}; !slices.Equal(got, want) {
		t.Fatalf("released bridges = %v, want %v", got, want)
	}
}

func TestDestroyLabWithoutContainersReleasesHostBridges(t *testing.T) {
	got := destroyBridgeLab(t, "brempty", false)
	if want := []string{
		"brempty/br-old:br-old",
		"brempty/br-topo:br-topo",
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
		"alla/br-old:br-old",
		"alla/br-topo:br-topo",
		"allb/br-old:br-old",
		"allb/br-topo:br-topo",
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
		"brlast/br-old:br-old",
		"brlast/br-topo:br-topo",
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

	if bridgeMasterMismatch(ep, clablinks.OwnedInterface{MasterName: "br01"}) {
		t.Fatal("did not expect a port attached to its bridge to mismatch")
	}
	if !bridgeMasterMismatch(ep, clablinks.OwnedInterface{}) {
		t.Fatal("expected a detached port to mismatch")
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
