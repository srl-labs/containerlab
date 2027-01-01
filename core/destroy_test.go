// Copyright 2020 Nokia
// Licensed under the BSD 3-Clause License.
// SPDX-License-Identifier: BSD-3-Clause

package core

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/charmbracelet/log"
	"github.com/google/go-cmp/cmp"
	clabconstants "github.com/srl-labs/containerlab/constants"
	claberrors "github.com/srl-labs/containerlab/errors"
	clabexec "github.com/srl-labs/containerlab/exec"
	clablabruntime "github.com/srl-labs/containerlab/labruntime"
	clablinks "github.com/srl-labs/containerlab/links"
	clabmocksmocknodes "github.com/srl-labs/containerlab/mocks/mocknodes"
	clabnodes "github.com/srl-labs/containerlab/nodes"
	clabnodestailscale "github.com/srl-labs/containerlab/nodes/tailscale"
	clabruntime "github.com/srl-labs/containerlab/runtime"
	clabtypes "github.com/srl-labs/containerlab/types"
	"go.uber.org/mock/gomock"
)

// deleteNodesConcurrently must return once the context is done, even with fewer workers than
// nodes: the workers stop on ctx.Done(), so an unguarded send to them would block forever.
// This is the path of the rollback of a cancelled deploy, which destroys with a 20s timeout.
func TestDeleteNodesConcurrentlyReturnsWhenContextIsDone(t *testing.T) {
	// an idle worker picks between a pending node and ctx.Done() at random, so the
	// scenario is repeated to make the hang near-certain without the guarded send
	for range 20 {
		ctrl := gomock.NewController(t)
		ctx, cancel := context.WithCancel(context.Background())

		nodes := map[string]clabnodes.Node{}
		for _, name := range []string{"n1", "n2", "n3", "n4"} {
			n := clabmocksmocknodes.NewMockNode(ctrl)
			n.EXPECT().Delete(gomock.Any()).DoAndReturn(func(context.Context) error {
				cancel() // the teardown deadline expires during the first deletion
				return context.Canceled
			}).AnyTimes()
			n.EXPECT().Config().Return(&clabtypes.NodeConfig{LongName: name}).AnyTimes()
			nodes[name] = n
		}

		done := make(chan struct{})
		go func() {
			deleteNodesConcurrently(ctx, nodes, 1)
			close(done)
		}()

		select {
		case <-done:
		case <-time.After(3 * time.Second):
			cancel()
			t.Fatal("deleteNodesConcurrently did not return after the context was done")
		}

		cancel()
	}
}

// makeCopyForDestroy must apply WithTopoPath (or WithLabNameOnly) before WithNodeFilter so that
// filterClabNodes runs against a loaded topology. This mirrors the option order used there.
func TestDestroyMakeCopyOptionOrder_nodeFilterAfterTopo(t *testing.T) {
	t.Parallel()

	topo := filepath.Join("test_data", "topo1.yml")

	c, err := NewContainerLab(
		WithTopoPath(topo, nil),
		WithNodeFilter([]string{"node1"}),
		WithSkippedBindsPathsCheck(),
	)
	if err != nil {
		t.Fatal(err)
	}

	if _, ok := c.Config.Topology.Nodes["node1"]; !ok {
		t.Fatal("expected node1 to remain after filter")
	}

	if _, ok := c.Config.Topology.Nodes["node2"]; ok {
		t.Fatal("expected node2 to be removed by node filter")
	}
}

func TestDestroyMakeCopyOptionOrder_nodeFilterBeforeTopoFails(t *testing.T) {
	t.Parallel()

	topo := filepath.Join("test_data", "topo1.yml")

	_, err := NewContainerLab(
		WithNodeFilter([]string{"node1"}),
		WithTopoPath(topo, nil),
		WithSkippedBindsPathsCheck(),
	)
	if err == nil {
		t.Fatal("expected error when node filter is applied before topology is loaded")
	}

	if !errors.Is(err, claberrors.ErrIncorrectInput) {
		t.Fatalf("expected ErrIncorrectInput, got %v", err)
	}
}

func TestWithLabNameOnly_setsNameWithoutTopologyFile(t *testing.T) {
	t.Parallel()

	c, err := NewContainerLab(WithLabNameOnly("my-lab"))
	if err != nil {
		t.Fatal(err)
	}

	if c.Config.Name != "my-lab" {
		t.Fatalf("Config.Name = %q, want my-lab", c.Config.Name)
	}

	if c.TopoPaths.TopologyFileIsSet() {
		t.Fatal("topology file should not be set for lab-name-only init")
	}

	// the ssh config of the lab is found by the lab name, so that destroy can remove it
	if got, want := c.TopoPaths.SSHConfigPath(), "/etc/ssh/ssh_config.d/clab-my-lab.conf"; got != want {
		t.Fatalf("SSHConfigPath = %q, want %q", got, want)
	}
}

type noopLabRuntime struct {
	clablabruntime.LabRuntime
}

func TestWithKeepMgmtNet_noopsForLabRuntime(t *testing.T) {
	t.Parallel()

	c := &CLab{
		LabRuntime:        noopLabRuntime{},
		globalRuntimeName: clablabruntime.ClabernetesRuntimeName,
	}

	if err := WithKeepMgmtNet()(c); err != nil {
		t.Fatalf("WithKeepMgmtNet returned error for lab runtime: %v", err)
	}
}

func TestAddMgmtNetworksFromContainers(t *testing.T) {
	m := &clabtypes.MgmtNet{Network: "clab"}
	c := &CLab{Config: &Config{Mgmt: m, MgmtNetworks: clabtypes.MgmtNetworks{m}}}

	ctr := func(network, bridge string) clabruntime.GenericContainer {
		return clabruntime.GenericContainer{
			NetworkName: network,
			Labels:      map[string]string{clabconstants.NodeMgmtNetBr: bridge},
		}
	}
	c.addMgmtNetworksFromContainers([]clabruntime.GenericContainer{
		ctr("clab", "br-clab"),
		ctr("oob", "br-oob"),
		ctr("oob", "br-oob"),
		ctr("host", ""),
		ctr("unknown", ""),
	})

	got := c.Config.MgmtNetworks
	if len(got) != 2 || got[1].Network != "oob" || got[1].Bridge != "br-oob" ||
		got[1].ExternalAccess == nil || !*got[1].ExternalAccess {
		t.Fatalf("MgmtNetworks = %+v", got)
	}
}

func TestMgmtNetworksForCleanupIncludesStateRecordedNetworks(t *testing.T) {
	t.Parallel()

	paths := &clabtypes.TopoPaths{}
	if err := paths.SetLabDir(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	main := &clabtypes.MgmtNet{Network: "clab-lab-main"}
	oob := &clabtypes.MgmtNet{Network: "clab-lab-oob"}

	seed := &CLab{
		TopoPaths: paths,
		Config:    &Config{Mgmt: main, MgmtNetworks: clabtypes.MgmtNetworks{main, oob}},
	}
	if err := seed.WriteState(context.Background()); err != nil {
		t.Fatal(err)
	}

	// The topology dropped the oob network; destroy must still delete it.
	c := &CLab{
		TopoPaths: paths,
		Config:    &Config{Mgmt: main, MgmtNetworks: clabtypes.MgmtNetworks{main}},
	}
	networks := c.mgmtNetworksForCleanup(context.Background())
	if len(networks) != 2 || networks[0] != main || networks[1].Network != "clab-lab-oob" ||
		networks[1].ExternalAccess == nil {
		t.Fatalf("mgmtNetworksForCleanup = %+v", networks)
	}

	// Without a state file only the topology-defined networks are returned.
	c.Config.MgmtNetworks = clabtypes.MgmtNetworks{main, oob}
	if err := os.Remove(paths.StateFile()); err != nil {
		t.Fatal(err)
	}
	networks = c.mgmtNetworksForCleanup(context.Background())
	if len(networks) != 2 || networks[0] != main || networks[1] != oob {
		t.Fatalf("mgmtNetworksForCleanup without state = %+v", networks)
	}
}

// destroyTestBehavior configures the fake runtime the destroy tests register under the
// "destroytest" name. The behavior is read by every instance NewContainerLab creates for
// the duration of one test.
type destroyTestBehavior struct {
	// containers is returned by the first ListContainers call.
	containers []clabruntime.GenericContainer
	// failCreateNet makes CreateNet return an error, which fails makeCopyForDestroy.
	failCreateNet bool
	// listErrAfterFirst makes every ListContainers call after the first return an
	// error, which fails the inner destroy after the copy was built.
	listErrAfterFirst bool
	// listEmptyAfterFirst makes every ListContainers call after the first return no
	// containers, so the inner destroy completes without touching nodes.
	listEmptyAfterFirst bool
	// labContainersRemain makes a listing of the containers of the whole lab, after the first
	// call, return containers even with listEmptyAfterFirst, as for a destroy that leaves some
	// nodes of the lab running.
	labContainersRemain bool
}

var destroyTestRuntimeBehavior atomic.Pointer[destroyTestBehavior]

// destroyTestListCalls counts ListContainers calls across every fake runtime instance
// the destroy tests create: the first call is the outer Destroy inventory, the later
// ones belong to the CLab copy makeCopyForDestroy builds.
var destroyTestListCalls atomic.Int32

var registerDestroyTestRuntimeOnce sync.Once

// registerDestroyTestRuntime registers a minimal fake container runtime the Destroy
// unit tests can drive without a container engine.
func registerDestroyTestRuntime() {
	registerDestroyTestRuntimeOnce.Do(func() {
		clabruntime.Register("destroytest", func() clabruntime.ContainerRuntime {
			return &fakeDestroyRuntime{}
		})
	})
}

// setDestroyTestBehavior installs the behavior for one test and resets the call
// bookkeeping the previous test left behind.
func setDestroyTestBehavior(t *testing.T, behavior *destroyTestBehavior) {
	t.Helper()

	destroyTestListCalls.Store(0)
	destroyTestRuntimeBehavior.Store(behavior)

	t.Cleanup(func() {
		destroyTestRuntimeBehavior.Store(nil)
	})
}

type fakeDestroyRuntime struct {
	clabruntime.ContainerRuntime
	mgmt   *clabtypes.MgmtNet
	config *clabruntime.RuntimeConfig
}

func (f *fakeDestroyRuntime) Init(opts ...clabruntime.RuntimeOption) error {
	for _, opt := range opts {
		opt(f)
	}

	return nil
}

func (f *fakeDestroyRuntime) WithConfig(cfg *clabruntime.RuntimeConfig) { f.config = cfg }

func (f *fakeDestroyRuntime) WithMgmtNet(mgmt *clabtypes.MgmtNet) { f.mgmt = mgmt }

func (f *fakeDestroyRuntime) Mgmt() *clabtypes.MgmtNet { return f.mgmt }

func (*fakeDestroyRuntime) GetName() string { return "destroytest" }

func (f *fakeDestroyRuntime) Config() clabruntime.RuntimeConfig {
	if f.config == nil {
		return clabruntime.RuntimeConfig{}
	}

	return *f.config
}

func (*fakeDestroyRuntime) GetRuntimeSocket() (string, error) { return "", nil }

func (f *fakeDestroyRuntime) ListContainers(
	_ context.Context,
	filters []*clabtypes.GenericFilter,
) ([]clabruntime.GenericContainer, error) {
	behavior := destroyTestRuntimeBehavior.Load()
	if behavior == nil {
		return nil, nil
	}

	if destroyTestListCalls.Add(1) > 1 {
		labListing := len(filters) == 1 && filters[0].Field == clabconstants.Containerlab
		switch {
		case behavior.labContainersRemain && labListing:
			return behavior.containers, nil
		case behavior.listErrAfterFirst:
			return nil, errors.New("synthetic runtime failure")
		case behavior.listEmptyAfterFirst:
			return nil, nil
		}
	}

	return behavior.containers, nil
}

func (*fakeDestroyRuntime) CreateNet(
	context.Context,
	...clabruntime.NetworkCreateOptions,
) error {
	behavior := destroyTestRuntimeBehavior.Load()
	if behavior != nil && behavior.failCreateNet {
		return errors.New("synthetic network creation failure")
	}

	return nil
}

func (*fakeDestroyRuntime) DeleteNet(context.Context) error { return nil }

func (*fakeDestroyRuntime) DeleteContainer(context.Context, string) error { return nil }

func (*fakeDestroyRuntime) GetContainerStatus(
	context.Context,
	string,
) clabruntime.ContainerStatus {
	return clabruntime.NotFound
}

// writeDestroyTestTopology writes a minimal topology file and returns its path.
func writeDestroyTestTopology(t *testing.T, labName string) string {
	t.Helper()

	return writeDestroyTestTopologyWithNodes(t, labName, "n1")
}

// writeDestroyTestTopologyWithNodes writes a topology file with the given nodes and returns its
// path. An empty node name writes a topology that defines no node at all.
func writeDestroyTestTopologyWithNodes(t *testing.T, labName, nodeName string) string {
	t.Helper()

	topoDir := t.TempDir()
	topo := filepath.Join(topoDir, labName+".clab.yml")

	definition := fmt.Sprintf("name: %s\ntopology:\n  nodes: {}\n", labName)
	if nodeName != "" {
		definition = fmt.Sprintf(
			"name: %s\ntopology:\n  nodes:\n    %s:\n      kind: linux\n      image: alpine:3\n",
			labName,
			nodeName,
		)
	}

	if err := os.WriteFile(topo, []byte(definition), 0o644); err != nil {
		t.Fatal(err)
	}

	return topo
}

// releaseSpecialLinkNodes drops the endpoints the special link nodes hold. Destroy removes them,
// and they are shared by the whole process, so a test must start from a clean state.
func releaseSpecialLinkNodes(t *testing.T) {
	t.Helper()

	specialNodes := append(clablinks.GetMgmtBrLinkNodes(), clablinks.GetHostLinkNode())
	for _, n := range specialNodes {
		for _, ep := range slices.Clone(n.GetEndpoints()) {
			if err := n.ReleaseEndpoint(ep); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// seedStateFile writes a state file with a topology baseline, an IPAM preference
// and a recorded management network into the given lab directory.
func seedStateFile(t *testing.T, labDir, nodeName string) {
	t.Helper()

	const definition = `topology:
  nodes:
    %s:
      kind: linux
      image: alpine:3
ipam:
  %s:
    ipv4: 192.0.2.5
mgmt-networks:
  - clab-main
`
	if err := os.WriteFile(
		filepath.Join(labDir, ".state.clab.yaml"),
		[]byte(fmt.Sprintf(definition, nodeName, nodeName)),
		0o644,
	); err != nil {
		t.Fatal(err)
	}
}

// stateInLabDir loads the state file of the given lab directory.
func stateInLabDir(t *testing.T, labDir string) *LabState {
	t.Helper()

	paths := &clabtypes.TopoPaths{}
	if err := paths.SetLabDir(labDir); err != nil {
		t.Fatal(err)
	}
	state, err := (&CLab{TopoPaths: paths}).LoadState()
	if err != nil {
		t.Fatal(err)
	}
	if state == nil {
		t.Fatalf("state file missing in %s", labDir)
	}
	return state
}

// TestDestroyCleanupReportsDestroyFailure reproduces issue 3467: with --cleanup a failed
// destroy must not be reported as success and must not delete the lab directory of a lab
// whose destroy failed.
func TestDestroyCleanupReportsDestroyFailure(t *testing.T) {
	registerDestroyTestRuntime()

	for _, tc := range []struct {
		name              string
		failCreateNet     bool
		listErrAfterFirst bool
	}{
		{name: "makeCopyForDestroy fails", failCreateNet: true},
		{name: "destroy fails after the copy was built", listErrAfterFirst: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			topo := writeDestroyTestTopology(t, "ovr")
			labDir := t.TempDir()

			behavior := &destroyTestBehavior{
				containers: []clabruntime.GenericContainer{{
					Names: []string{"clab-ovr-n1"},
					Labels: map[string]string{
						clabconstants.TopoFile:   topo,
						clabconstants.NodeLabDir: labDir,
					},
				}},
				failCreateNet:     tc.failCreateNet,
				listErrAfterFirst: tc.listErrAfterFirst,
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

			err = c.Destroy(
				context.Background(),
				WithDestroyMaxWorkers(1),
				WithDestroyCleanup(),
			)
			if err == nil {
				t.Fatal("destroy reported success although the destroy failed")
			}

			if _, statErr := os.Stat(labDir); statErr != nil {
				t.Fatalf("lab directory of the failed destroy was removed: %v", statErr)
			}
		})
	}
}

// TestDestroyCleanupRemovesLabDirsOnSuccess checks that --cleanup keeps removing lab
// directories of labs that were destroyed successfully.
func TestDestroyCleanupRemovesLabDirsOnSuccess(t *testing.T) {
	registerDestroyTestRuntime()
	withTestHostsFiles(t, t.TempDir())

	topo := writeDestroyTestTopology(t, "ok")
	labDir := t.TempDir()

	behavior := &destroyTestBehavior{
		containers: []clabruntime.GenericContainer{{
			Names: []string{"clab-ok-n1"},
			Labels: map[string]string{
				clabconstants.TopoFile:   topo,
				clabconstants.NodeLabDir: labDir,
			},
		}},
		listEmptyAfterFirst: true,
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

	if err := c.Destroy(
		context.Background(),
		WithDestroyMaxWorkers(1),
		WithDestroyCleanup(),
	); err != nil {
		t.Fatalf("destroy failed: %v", err)
	}

	if _, statErr := os.Stat(labDir); !os.IsNotExist(statErr) {
		t.Fatalf("lab directory of a destroyed lab was not removed: %v", statErr)
	}
}

// TestDestroyWithoutCleanupClearsDeployedTopology reproduces GitHub issue #3643:
// a destroy without --cleanup keeps the state file for IPAM reuse, but must drop
// the topology baseline so the next deploy runs fresh instead of reconciling.
func TestDestroyWithoutCleanupClearsDeployedTopology(t *testing.T) {
	registerDestroyTestRuntime()
	withTestHostsFiles(t, t.TempDir())

	topo := writeDestroyTestTopology(t, "st")
	labDir := t.TempDir()
	seedStateFile(t, labDir, "n1")

	behavior := &destroyTestBehavior{
		containers: []clabruntime.GenericContainer{{
			Names: []string{"clab-st-n1"},
			Labels: map[string]string{
				clabconstants.TopoFile:   topo,
				clabconstants.NodeLabDir: filepath.Join(labDir, "n1"),
			},
		}},
		listEmptyAfterFirst: true,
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

	if err := c.Destroy(context.Background(), WithDestroyMaxWorkers(1)); err != nil {
		t.Fatalf("destroy failed: %v", err)
	}

	state := stateInLabDir(t, labDir)
	if state.Topology != nil {
		t.Fatalf("topology baseline kept after destroy: %+v", state.Topology)
	}
	if state.IPAM["n1"].IPv4 != "192.0.2.5" {
		t.Fatalf("IPAM preference lost: %+v", state.IPAM)
	}
	if len(state.MgmtNetworks) != 1 || state.MgmtNetworks[0] != "clab-main" {
		t.Fatalf("mgmt networks lost: %+v", state.MgmtNetworks)
	}
}

// TestDestroyHostOnlyLabClearsDeployedTopology reproduces GitHub issue #3643 for
// labs without containers: destroy returns before the per-lab loop, so the state
// file must be cleared on that path too.
func TestDestroyHostOnlyLabClearsDeployedTopology(t *testing.T) {
	topoDir := t.TempDir()
	topo := filepath.Join(topoDir, "hostonly.clab.yml")
	const definition = `name: hostonly
topology:
  nodes:
    host:
      kind: host
      exec:
        - echo hello
`
	if err := os.WriteFile(topo, []byte(definition), 0o644); err != nil {
		t.Fatal(err)
	}
	labDir := filepath.Join(topoDir, "clab-hostonly")
	if err := os.MkdirAll(labDir, 0o755); err != nil {
		t.Fatal(err)
	}
	seedStateFile(t, labDir, "host")

	c, err := NewContainerLab(
		WithTopoPath(topo, nil),
		WithSkippedBindsPathsCheck(),
	)
	if err != nil {
		t.Fatal(err)
	}

	if err := c.Destroy(context.Background()); err != nil {
		t.Fatalf("destroy failed: %v", err)
	}

	state := stateInLabDir(t, labDir)
	if state.Topology != nil {
		t.Fatalf("topology baseline kept after destroy: %+v", state.Topology)
	}
	if state.IPAM["host"].IPv4 != "192.0.2.5" {
		t.Fatalf("IPAM preference lost: %+v", state.IPAM)
	}
}

var registerMgmtNetsDestroyRuntimeOnce sync.Once

// registerMgmtNetsDestroyRuntime registers the fake destroy runtime that supports
// multiple management networks and records the ones it deletes.
func registerMgmtNetsDestroyRuntime() {
	registerMgmtNetsDestroyRuntimeOnce.Do(func() {
		clabruntime.Register("mgmtnetsdestroytest", func() clabruntime.ContainerRuntime {
			return &fakeMgmtNetsDestroyRuntime{deletedNets: new([]string)}
		})
	})
}

type fakeMgmtNetsDestroyRuntime struct {
	fakeDestroyRuntime
	// deletedNets records the management networks DeleteNet was called for. The
	// copies ForMgmtNet binds to other networks share it.
	deletedNets *[]string
}

func (*fakeMgmtNetsDestroyRuntime) GetName() string { return "mgmtnetsdestroytest" }

func (f *fakeMgmtNetsDestroyRuntime) ForMgmtNet(
	m *clabtypes.MgmtNet,
) clabruntime.ContainerRuntime {
	c := *f
	c.mgmt = m
	return &c
}

func (f *fakeMgmtNetsDestroyRuntime) DeleteNet(context.Context) error {
	*f.deletedNets = append(*f.deletedNets, f.mgmt.Network)
	return nil
}

// TestDestroyWithNoContainersDeletesMgmtNetworks checks that a destroy that finds
// no containers still deletes the management networks of the lab, which a deploy
// that failed before it created a container, or an interrupted destroy, leaves
// behind.
func TestDestroyWithNoContainersDeletesMgmtNetworks(t *testing.T) {
	registerMgmtNetsDestroyRuntime()

	tests := map[string]struct {
		options []DestroyOption
		// seedState writes a lab state that records the clab-main network, as an
		// earlier deploy of the lab does
		seedState bool
		want      []string
	}{
		"deleted": {
			want: []string{"clab-leftover"},
		},
		"deleted with the networks of the lab state": {
			seedState: true,
			want:      []string{"clab-leftover", "clab-main"},
		},
		"kept with keep-mgmt-net": {
			options: []DestroyOption{WithDestroyKeepMgmtNet()},
		},
		"kept with a node filter": {
			options: []DestroyOption{WithDestroyNodeFilter([]string{"n1"})},
		},
		"kept with all": {
			options: []DestroyOption{WithDestroyAll()},
		},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			setDestroyTestBehavior(t, &destroyTestBehavior{})

			topoDir := t.TempDir()
			topo := filepath.Join(topoDir, "leftover.clab.yml")
			const definition = `name: leftover
mgmt:
  network: clab-leftover
topology:
  nodes:
    n1:
      kind: linux
      image: alpine:3
`
			if err := os.WriteFile(topo, []byte(definition), 0o644); err != nil {
				t.Fatal(err)
			}
			if tt.seedState {
				labDir := filepath.Join(topoDir, "clab-leftover")
				if err := os.MkdirAll(labDir, 0o755); err != nil {
					t.Fatal(err)
				}
				seedStateFile(t, labDir, "n1")
			}

			c, err := NewContainerLab(
				WithTimeout(time.Minute),
				WithTopoPath(topo, nil),
				WithRuntime("mgmtnetsdestroytest", &clabruntime.RuntimeConfig{}),
				WithSkippedBindsPathsCheck(),
			)
			if err != nil {
				t.Fatal(err)
			}

			if err := c.Destroy(context.Background(), tt.options...); err != nil {
				t.Fatalf("destroy failed: %v", err)
			}

			rt, ok := c.Runtimes["mgmtnetsdestroytest"].(*fakeMgmtNetsDestroyRuntime)
			if !ok {
				t.Fatalf("unexpected runtime %T", c.Runtimes["mgmtnetsdestroytest"])
			}
			if diff := cmp.Diff(tt.want, *rt.deletedNets); diff != "" {
				t.Fatalf("deleted management networks mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

// TestFilteredDestroyKeepsDeployedTopology checks that a destroy with a node
// filter keeps the topology baseline: the lab is only partially destroyed, so
// the next deploy must reconcile it instead of running fresh.
func TestFilteredDestroyKeepsDeployedTopology(t *testing.T) {
	registerDestroyTestRuntime()
	withTestHostsFiles(t, t.TempDir())

	topo := writeDestroyTestTopology(t, "flt")
	labDir := t.TempDir()
	seedStateFile(t, labDir, "n1")

	behavior := &destroyTestBehavior{
		containers: []clabruntime.GenericContainer{{
			Names: []string{"clab-flt-n1"},
			Labels: map[string]string{
				clabconstants.TopoFile:   topo,
				clabconstants.NodeLabDir: filepath.Join(labDir, "n1"),
			},
		}},
		listEmptyAfterFirst: true,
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

	err = c.Destroy(
		context.Background(),
		WithDestroyMaxWorkers(1),
		WithDestroyNodeFilter([]string{"n1"}),
	)
	if err != nil {
		t.Fatalf("destroy failed: %v", err)
	}

	state := stateInLabDir(t, labDir)
	if state.Topology == nil {
		t.Fatal("topology baseline dropped by a filtered destroy")
	}
}

var registerRemovedNodesRuntimeOnce sync.Once

// registerRemovedNodesRuntime registers a fake runtime that applies the container filters and
// records the containers it deletes.
func registerRemovedNodesRuntime() {
	registerRemovedNodesRuntimeOnce.Do(func() {
		clabruntime.Register("removednodestest", func() clabruntime.ContainerRuntime {
			return &fakeRemovedNodesRuntime{}
		})
	})
}

// removedNodesContainers holds the containers of the fake runtime by name. The runtime
// instances of a test share it, as they would share a container engine.
var removedNodesContainers sync.Map

// removedNodesFailDelete makes the fake runtime fail to delete containers, to check that a
// destroy leaving a container behind is reported as a failure.
var removedNodesFailDelete atomic.Bool

// removedNodesFailNames makes the fake runtime fail to delete the named containers only, so a
// test can fail one kind of deletion while the other succeeds.
var removedNodesFailNames sync.Map

type fakeRemovedNodesRuntime struct {
	fakeDestroyRuntime
}

func (*fakeRemovedNodesRuntime) GetName() string { return "removednodestest" }

func (*fakeRemovedNodesRuntime) ListContainers(
	_ context.Context,
	filters []*clabtypes.GenericFilter,
) ([]clabruntime.GenericContainer, error) {
	var result []clabruntime.GenericContainer

	removedNodesContainers.Range(func(name, value any) bool {
		labels := value.(map[string]string)
		for _, f := range filters {
			value, ok := labels[f.Field]
			if f.FilterType == "name" {
				value, ok = name.(string), true
			}
			if !ok || (f.Operator != "exists" && value != f.Match) {
				return true
			}
		}
		result = append(result, clabruntime.GenericContainer{
			Names:  []string{name.(string)},
			Labels: labels,
		})
		return true
	})

	return result, nil
}

func (*fakeRemovedNodesRuntime) DeleteContainer(_ context.Context, name string) error {
	if removedNodesFailDelete.Load() {
		return fmt.Errorf("synthetic container deletion failure")
	}

	if _, fail := removedNodesFailNames.Load(name); fail {
		return fmt.Errorf("synthetic container deletion failure for %s", name)
	}

	removedNodesContainers.Delete(name)

	return nil
}

// Exec answers the logout of a Tailscale sidecar, which a deleted sidecar goes through.
func (*fakeRemovedNodesRuntime) Exec(
	context.Context,
	string,
	*clabexec.ExecCmd,
) (*clabexec.ExecResult, error) {
	return &clabexec.ExecResult{}, nil
}

func (*fakeRemovedNodesRuntime) GetContainerStatus(
	_ context.Context,
	name string,
) clabruntime.ContainerStatus {
	if _, ok := removedNodesContainers.Load(name); ok {
		return clabruntime.Running
	}
	return clabruntime.NotFound
}

// TestDestroyDeletesNodesRemovedFromTopology reproduces GitHub issue #3500: the topology
// file, which defines only the node n1, was edited after the lab was deployed.
func TestDestroyDeletesNodesRemovedFromTopology(t *testing.T) {
	registerRemovedNodesRuntime()

	const n1 = "clab-edited-n1"

	// container describes a container of the lab by the labels it has on top of the lab name
	type container struct {
		node     string
		root     string
		toolType string
		// otherLabDir marks a container deployed from a topology file in another directory
		otherLabDir bool
	}

	tests := map[string]struct {
		containers map[string]container
		options    []DestroyOption
		want       []string
		// noNodes writes a topology file that defines no node at all, as an editor emptying
		// the nodes section leaves it. destroy must still delete the deployed containers.
		noNodes bool
		// removeLabDir checks that --cleanup removed the lab directory
		removeLabDir bool
	}{
		"removed node": {
			containers: map[string]container{
				n1:               {node: "n1"},
				"clab-edited-n2": {node: "n2"},
			},
		},
		"removed node with cleanup": {
			containers: map[string]container{
				n1:               {node: "n1"},
				"clab-edited-n2": {node: "n2"},
			},
			options:      []DestroyOption{WithDestroyCleanup()},
			removeLabDir: true,
		},
		"removed node with all": {
			containers: map[string]container{
				n1:               {node: "n1"},
				"clab-edited-n2": {node: "n2"},
			},
			options: []DestroyOption{WithDestroyAll()},
		},
		"removed node with several containers": {
			containers: map[string]container{
				n1:                 {node: "n1"},
				"clab-edited-n2-a": {node: "n2-a", root: "n2"},
				"clab-edited-n2-1": {node: "n2-1", root: "n2"},
			},
		},
		"no deployed node left in the topology": {
			containers: map[string]container{
				"clab-edited-n2": {node: "n2"},
			},
		},
		"topology without any node": {
			containers: map[string]container{
				"clab-edited-n2": {node: "n2"},
			},
			noNodes: true,
		},
		"topology without any node with cleanup": {
			containers: map[string]container{
				"clab-edited-n2": {node: "n2"},
			},
			noNodes:      true,
			options:      []DestroyOption{WithDestroyCleanup()},
			removeLabDir: true,
		},
		"topology without any node keeps another lab directory": {
			containers: map[string]container{
				"clab-edited-n2": {node: "n2", otherLabDir: true},
			},
			noNodes: true,
			want:    []string{"clab-edited-n2"},
		},
		"node of another lab directory is kept": {
			containers: map[string]container{
				n1:               {node: "n1"},
				"clab-edited-n2": {node: "n2", otherLabDir: true},
			},
			want: []string{"clab-edited-n2"},
		},
		"only nodes of another lab directory": {
			containers: map[string]container{
				"clab-edited-n2": {node: "n2", otherLabDir: true},
			},
			want: []string{"clab-edited-n2"},
		},
		"tool container is kept": {
			containers: map[string]container{
				n1:                 {node: "n1"},
				"clab-edited-tool": {node: "tool", toolType: "other"},
			},
			want: []string{"clab-edited-tool"},
		},
		"removed node is kept with a node filter": {
			containers: map[string]container{
				n1:               {node: "n1"},
				"clab-edited-n2": {node: "n2"},
			},
			options: []DestroyOption{WithDestroyNodeFilter([]string{"n1"})},
			want:    []string{"clab-edited-n2"},
		},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			withTestHostsFiles(t, t.TempDir())
			removedNodesContainers.Clear()
			t.Cleanup(removedNodesContainers.Clear)

			releaseSpecialLinkNodes(t)

			node := "n1"
			if tt.noNodes {
				node = ""
			}
			topo := writeDestroyTestTopologyWithNodes(t, "edited", node)
			labDir := filepath.Join(filepath.Dir(topo), "clab-edited")
			if err := os.MkdirAll(labDir, 0o755); err != nil {
				t.Fatal(err)
			}

			for name, ctr := range tt.containers {
				ctrTopo, ctrLabDir := topo, labDir
				if ctr.otherLabDir {
					ctrTopo, ctrLabDir = "/other/edited.clab.yml", "/other/clab-edited"
				}
				labels := map[string]string{
					clabconstants.Containerlab: "edited",
					clabconstants.NodeName:     ctr.node,
					clabconstants.TopoFile:     ctrTopo,
					clabconstants.NodeLabDir:   filepath.Join(ctrLabDir, ctr.node),
				}
				if ctr.root != "" {
					labels[clabconstants.RootNodeName] = ctr.root
				}
				if ctr.toolType != "" {
					labels[clabconstants.ToolType] = ctr.toolType
				}
				removedNodesContainers.Store(name, labels)
			}

			c, err := NewContainerLab(
				WithTimeout(time.Minute),
				WithTopoPath(topo, nil),
				WithRuntime("removednodestest", &clabruntime.RuntimeConfig{}),
				WithSkippedBindsPathsCheck(),
			)
			if err != nil {
				t.Fatal(err)
			}

			if err := c.Destroy(context.Background(), tt.options...); err != nil {
				t.Fatalf("destroy failed: %v", err)
			}

			var got []string
			removedNodesContainers.Range(func(name, _ any) bool {
				got = append(got, name.(string))
				return true
			})
			if diff := cmp.Diff(tt.want, got); diff != "" {
				t.Fatalf("containers left after destroy mismatch (-want +got):\n%s", diff)
			}

			if _, err := os.Stat(labDir); tt.removeLabDir && err == nil {
				t.Fatalf("lab directory %s was not removed", labDir)
			}
		})
	}
}

// TestDestroyReportsContainersLeftBehind checks that a destroy whose container deletion fails is
// reported as an error, so that --cleanup keeps the lab directory and the state a later attempt
// needs instead of discarding them while the container still runs.
func TestDestroyReportsContainersLeftBehind(t *testing.T) {
	registerRemovedNodesRuntime()
	withTestHostsFiles(t, t.TempDir())

	removedNodesContainers.Clear()
	t.Cleanup(removedNodesContainers.Clear)

	removedNodesFailDelete.Store(true)
	t.Cleanup(func() { removedNodesFailDelete.Store(false) })

	releaseSpecialLinkNodes(t)

	topo := writeDestroyTestTopology(t, "edited")
	labDir := filepath.Join(filepath.Dir(topo), "clab-edited")
	if err := os.MkdirAll(labDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// n1 is still in the topology file, n2 was removed from it: both deletions fail
	for _, node := range []string{"n1", "n2"} {
		removedNodesContainers.Store("clab-edited-"+node, map[string]string{
			clabconstants.Containerlab: "edited",
			clabconstants.NodeName:     node,
			clabconstants.TopoFile:     topo,
			clabconstants.NodeLabDir:   filepath.Join(labDir, node),
		})
	}

	c, err := NewContainerLab(
		WithTimeout(time.Minute),
		WithTopoPath(topo, nil),
		WithRuntime("removednodestest", &clabruntime.RuntimeConfig{}),
		WithSkippedBindsPathsCheck(),
	)
	if err != nil {
		t.Fatal(err)
	}

	if err := c.Destroy(context.Background(), WithDestroyCleanup()); err == nil {
		t.Fatal("expected an error when the containers could not be deleted")
	}

	if _, err := os.Stat(labDir); err != nil {
		t.Fatalf("lab directory %s was removed although its containers remain: %v", labDir, err)
	}

	for _, node := range []string{"n1", "n2"} {
		if _, ok := removedNodesContainers.Load("clab-edited-" + node); !ok {
			t.Fatalf("container of node %s should still be there", node)
		}
	}
}

// TestDestroyReportsDefinedNodeLeftBehind checks that a still-defined node whose deletion fails
// is reported too, not only a removed one. Without it, --cleanup would remove the lab directory
// while a node of the topology file is still running.
func TestDestroyReportsDefinedNodeLeftBehind(t *testing.T) {
	registerRemovedNodesRuntime()
	withTestHostsFiles(t, t.TempDir())

	removedNodesContainers.Clear()
	removedNodesFailNames.Clear()
	t.Cleanup(func() {
		removedNodesContainers.Clear()
		removedNodesFailNames.Clear()
	})

	releaseSpecialLinkNodes(t)

	// n1 is still in the topology file, n2 was removed from it. Only n1 fails to delete, so
	// the error of the node-based deletion is the only one that can be reported.
	topo := writeDestroyTestTopology(t, "edited")
	labDir := filepath.Join(filepath.Dir(topo), "clab-edited")
	if err := os.MkdirAll(labDir, 0o755); err != nil {
		t.Fatal(err)
	}

	for _, node := range []string{"n1", "n2"} {
		removedNodesContainers.Store("clab-edited-"+node, map[string]string{
			clabconstants.Containerlab: "edited",
			clabconstants.NodeName:     node,
			clabconstants.TopoFile:     topo,
			clabconstants.NodeLabDir:   filepath.Join(labDir, node),
		})
	}
	removedNodesFailNames.Store("clab-edited-n1", true)

	c, err := NewContainerLab(
		WithTimeout(time.Minute),
		WithTopoPath(topo, nil),
		WithRuntime("removednodestest", &clabruntime.RuntimeConfig{}),
		WithSkippedBindsPathsCheck(),
	)
	if err != nil {
		t.Fatal(err)
	}

	if err := c.Destroy(context.Background(), WithDestroyCleanup()); err == nil {
		t.Fatal("expected an error when a node of the topology file could not be deleted")
	}

	if _, err := os.Stat(labDir); err != nil {
		t.Fatalf("lab directory %s was removed although its node remains: %v", labDir, err)
	}

	// the removed node was deleted, the defined one is still there
	if _, ok := removedNodesContainers.Load("clab-edited-n2"); ok {
		t.Fatal("the removed node should have been deleted")
	}
	if _, ok := removedNodesContainers.Load("clab-edited-n1"); !ok {
		t.Fatal("the node whose deletion failed should still be there")
	}
}

// TestDestroyDeletesTailscaleSidecarOfEmptiedTopology checks that a generated Tailscale sidecar
// of an emptied topology is deleted too. A topology file without nodes has no node-based
// discovery of the generated containers, so the removed-node listing has to include them.
func TestDestroyDeletesTailscaleSidecarOfEmptiedTopology(t *testing.T) {
	registerRemovedNodesRuntime()
	withTestHostsFiles(t, t.TempDir())

	removedNodesContainers.Clear()
	t.Cleanup(removedNodesContainers.Clear)

	releaseSpecialLinkNodes(t)

	topo := writeDestroyTestTopologyWithNodes(t, "edited", "")
	labDir := filepath.Join(filepath.Dir(topo), "clab-edited")
	if err := os.MkdirAll(labDir, 0o755); err != nil {
		t.Fatal(err)
	}

	removedNodesContainers.Store("clab-edited-n1-ts", map[string]string{
		clabconstants.Containerlab: "edited",
		clabconstants.NodeName:     "n1-ts",
		clabconstants.NodeKind:     clabnodestailscale.KindName,
		clabconstants.InternalNode: "true",
		clabconstants.TopoFile:     topo,
		clabconstants.NodeLabDir:   filepath.Join(labDir, "n1-ts"),
	})

	c, err := NewContainerLab(
		WithTimeout(time.Minute),
		WithTopoPath(topo, nil),
		WithRuntime("removednodestest", &clabruntime.RuntimeConfig{}),
		WithSkippedBindsPathsCheck(),
	)
	if err != nil {
		t.Fatal(err)
	}

	if err := c.Destroy(context.Background(), WithDestroyCleanup()); err != nil {
		t.Fatalf("destroy failed: %v", err)
	}

	if _, ok := removedNodesContainers.Load("clab-edited-n1-ts"); ok {
		t.Fatal("the Tailscale sidecar of the emptied topology should have been deleted")
	}
}

// TestDestroyByLabNameDeletesEveryNamedContainer checks that a destroy that has no topology file
// to compare against still deletes every container that carries the lab name, wherever it was
// deployed from. There is no lab directory to narrow the listing to.
func TestDestroyByLabNameDeletesEveryNamedContainer(t *testing.T) {
	registerRemovedNodesRuntime()
	withTestHostsFiles(t, t.TempDir())

	removedNodesContainers.Clear()
	t.Cleanup(removedNodesContainers.Clear)

	for _, dir := range []string{"first", "second"} {
		removedNodesContainers.Store("clab-shared-"+dir, map[string]string{
			clabconstants.Containerlab: "shared",
			clabconstants.NodeName:     dir,
			clabconstants.TopoFile:     filepath.Join("/", dir, "lab.clab.yml"),
			clabconstants.NodeLabDir:   filepath.Join("/", dir, "clab-shared", dir),
		})
	}

	c, err := NewContainerLab(
		WithTimeout(time.Minute),
		WithLabNameOnly("shared"),
		WithRuntime("removednodestest", &clabruntime.RuntimeConfig{}),
		WithSkippedBindsPathsCheck(),
	)
	if err != nil {
		t.Fatal(err)
	}

	if err := c.Destroy(context.Background()); err != nil {
		t.Fatalf("destroy failed: %v", err)
	}

	var left []string
	removedNodesContainers.Range(func(name, _ any) bool {
		left = append(left, name.(string))
		return true
	})
	want := []string(nil)
	if diff := cmp.Diff(want, left); diff != "" {
		t.Fatalf("containers left after destroy mismatch (-want +got):\n%s", diff)
	}
}

// TestDestroyLogsToContextLogger checks that a destroy logs to the logger in its context,
// so that a program embedding containerlab can collect the output of each lab.
func TestDestroyLogsToContextLogger(t *testing.T) {
	registerDestroyTestRuntime()
	withTestHostsFiles(t, t.TempDir())

	topo := writeDestroyTestTopology(t, "ok")

	setDestroyTestBehavior(t, &destroyTestBehavior{
		containers: []clabruntime.GenericContainer{{
			Names: []string{"clab-ok-n1"},
			Labels: map[string]string{
				clabconstants.TopoFile:   topo,
				clabconstants.NodeLabDir: t.TempDir(),
			},
		}},
		listEmptyAfterFirst: true,
	})

	c, err := NewContainerLab(
		WithTimeout(time.Minute),
		WithTopoPath(topo, nil),
		WithRuntime("destroytest", &clabruntime.RuntimeConfig{}),
		WithSkippedBindsPathsCheck(),
	)
	if err != nil {
		t.Fatal(err)
	}

	// the default logger logs at the debug level too, so that a message sent to it shows up
	var global bytes.Buffer
	oldLevel := log.GetLevel()
	log.SetLevel(log.DebugLevel)
	log.SetOutput(&global)
	defer func() {
		log.SetLevel(oldLevel)
		log.SetOutput(os.Stderr)
	}()

	var labLog bytes.Buffer
	logger := log.NewWithOptions(&labLog, log.Options{Level: log.DebugLevel})

	err = c.Destroy(log.WithContext(context.Background(), logger), WithDestroyMaxWorkers(1))
	if err != nil {
		t.Fatalf("destroy failed: %v", err)
	}

	const msg = "got the following topologies for destroy"
	if !strings.Contains(labLog.String(), msg) {
		t.Fatalf("destroy did not log to the context logger:\n%s", labLog.String())
	}
	if strings.Contains(global.String(), msg) {
		t.Fatalf("destroy logged to the global logger:\n%s", global.String())
	}
}

// TestDestroyLabDirsKeepsFailedLabDirs checks destroyLabDirs directly: only the lab
// directories of successful destroys are removed.
func TestDestroyLabDirsKeepsFailedLabDirs(t *testing.T) {
	t.Parallel()

	removed := t.TempDir()
	kept := t.TempDir()

	c := &CLab{}

	err := c.destroyLabDirs(
		context.Background(),
		map[string]string{
			"a.clab.yml": removed,
			"b.clab.yml": kept,
		},
		false,
		map[string]bool{kept: true},
	)
	if err != nil {
		t.Fatal(err)
	}

	if _, statErr := os.Stat(removed); !os.IsNotExist(statErr) {
		t.Fatalf("lab directory of a destroyed lab was not removed: %v", statErr)
	}
	if _, statErr := os.Stat(kept); statErr != nil {
		t.Fatalf("lab directory of the failed destroy was removed: %v", statErr)
	}
}

// TestDestroyWithNoContainersRemovesOnlyOwnLabDir reproduces GitHub issue #3499:
// `clab destroy --cleanup` with no running containers deleted an arbitrary clab-*
// directory (the first glob match) instead of the lab's own directory.
func TestDestroyWithNoContainersRemovesOnlyOwnLabDir(t *testing.T) {
	t.Parallel()

	topoDir := t.TempDir()
	topoName := "vyos-clos"
	topoPath := filepath.Join(topoDir, topoName+".clab.yml")
	const definition = `name: %s
topology:
  nodes:
    n1:
      kind: linux
      image: alpine:3
`
	if err := os.WriteFile(topoPath, []byte(fmt.Sprintf(definition, topoName)), 0o644); err != nil {
		t.Fatal(err)
	}

	// Simulate the situation from the bug report: several clab-* directories exist
	// next to the topology file, including unrelated ones.
	for _, dir := range []string{"clab-clos01", "clab-docs", "clab-vyos-clos", "clab-mikrotik-vyos"} {
		if err := os.MkdirAll(filepath.Join(topoDir, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// Sentinel files to prove which dirs survived.
	for _, dir := range []string{"clab-clos01", "clab-docs", "clab-mikrotik-vyos", "clab-vyos-clos"} {
		if err := os.WriteFile(
			filepath.Join(topoDir, dir, "sentinel"),
			[]byte(dir),
			0o644,
		); err != nil {
			t.Fatal(err)
		}
	}

	c, err := NewContainerLab(
		WithTimeout(time.Minute),
		WithTopoPath(topoPath, nil),
		WithSkippedBindsPathsCheck(),
	)
	if err != nil {
		t.Fatal(err)
	}
	if c.Config.Name != topoName {
		t.Fatalf("Config.Name = %q, want %q", c.Config.Name, topoName)
	}
	expectedLabDir := filepath.Join(topoDir, "clab-"+topoName)
	if got := c.TopoPaths.TopologyLabDir(); got != expectedLabDir {
		t.Fatalf("TopologyLabDir = %q, want %q", got, expectedLabDir)
	}

	// No containers -> empty topos map triggers the fallback branch.
	if err := c.destroyLabDirs(
		context.Background(),
		map[string]string{},
		false,
		map[string]bool{},
	); err != nil {
		t.Fatalf("destroyLabDirs failed: %v", err)
	}

	// Only the expected lab directory should be removed.
	if _, err := os.Stat(expectedLabDir); !os.IsNotExist(err) {
		t.Fatalf("expected lab dir %q to be removed, stat: %v", expectedLabDir, err)
	}
	for _, dir := range []string{"clab-clos01", "clab-docs", "clab-mikrotik-vyos"} {
		p := filepath.Join(topoDir, dir)
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("unrelated dir %q should not have been removed: %v", p, err)
		}
	}
}

func TestDestroyWithNoContainersAndAllPreservesDirs(t *testing.T) {
	t.Parallel()

	topoDir := t.TempDir()
	topoName := "vyos-clos"
	topoPath := filepath.Join(topoDir, topoName+".clab.yml")
	const definition = `name: %s
topology:
  nodes:
    n1:
      kind: linux
      image: alpine:3
`
	if err := os.WriteFile(topoPath, []byte(fmt.Sprintf(definition, topoName)), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{"clab-clos01", "clab-vyos-clos"} {
		if err := os.MkdirAll(filepath.Join(topoDir, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	c, err := NewContainerLab(
		WithTimeout(time.Minute),
		WithTopoPath(topoPath, nil),
		WithSkippedBindsPathsCheck(),
	)
	if err != nil {
		t.Fatal(err)
	}

	// all=true must not delete anything when no containers are found.
	if err := c.destroyLabDirs(
		context.Background(),
		map[string]string{},
		true,
		map[string]bool{},
	); err != nil {
		t.Fatalf("destroyLabDirs failed: %v", err)
	}
	for _, dir := range []string{"clab-clos01", "clab-vyos-clos"} {
		p := filepath.Join(topoDir, dir)
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("dir %q should have been preserved when all=true: %v", p, err)
		}
	}
}

func TestDestroyWithNoContainersRefusesMismatchedDir(t *testing.T) {
	t.Parallel()

	// Build a CLab where TopologyLabDir basename does not match Config.Name.
	// The safety check must refuse deletion.
	tmp := t.TempDir()
	mismatched := filepath.Join(tmp, "clab-docs")
	if err := os.MkdirAll(mismatched, 0o755); err != nil {
		t.Fatal(err)
	}
	// Create TopoPaths manually with mismatched labDir.
	paths := &clabtypes.TopoPaths{}
	// SetLabDir sets the lab dir directly, so the basename can disagree with Config.Name.
	if err := paths.SetLabDir(mismatched); err != nil {
		t.Fatal(err)
	}

	c := &CLab{
		Config:    &Config{Name: "vyos-clos"},
		TopoPaths: paths,
	}

	if err := c.destroyLabDirs(
		context.Background(),
		map[string]string{},
		false,
		map[string]bool{},
	); err != nil {
		t.Fatalf("destroyLabDirs failed: %v", err)
	}
	if _, err := os.Stat(mismatched); err != nil {
		t.Fatalf("mismatched dir %q must not be deleted: %v", mismatched, err)
	}
}

func TestDestroyWithNoContainersMissingDirIsNoop(t *testing.T) {
	t.Parallel()

	topoDir := t.TempDir()
	topoName := "vyos-clos"
	topoPath := filepath.Join(topoDir, topoName+".clab.yml")
	const definition = `name: %s
topology:
  nodes:
    n1:
      kind: linux
      image: alpine:3
`
	if err := os.WriteFile(topoPath, []byte(fmt.Sprintf(definition, topoName)), 0o644); err != nil {
		t.Fatal(err)
	}

	c, err := NewContainerLab(
		WithTimeout(time.Minute),
		WithTopoPath(topoPath, nil),
		WithSkippedBindsPathsCheck(),
	)
	if err != nil {
		t.Fatal(err)
	}

	// Lab dir does not exist on disk; cleanup should be a no-op, not error, and
	// must not delete other clab-* dirs.
	unrelated := filepath.Join(topoDir, "clab-clos01")
	if err := os.MkdirAll(unrelated, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := c.destroyLabDirs(
		context.Background(),
		map[string]string{},
		false,
		map[string]bool{},
	); err != nil {
		t.Fatalf("destroyLabDirs failed: %v", err)
	}
	if _, err := os.Stat(unrelated); err != nil {
		t.Fatalf("unrelated dir %q should be preserved: %v", unrelated, err)
	}
}

func TestDestroyWithNoContainersByNameWithEnvBaseRemovesLabDir(t *testing.T) {
	baseDir := t.TempDir()
	expected := filepath.Join(baseDir, "clab-my-lab")
	if err := os.MkdirAll(expected, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(expected, "sentinel"), []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	unrelated := filepath.Join(baseDir, "clab-other")
	if err := os.MkdirAll(unrelated, 0o755); err != nil {
		t.Fatal(err)
	}

	t.Setenv("CLAB_LABDIR_BASE", baseDir)

	c, err := NewContainerLab(
		WithTimeout(time.Minute),
		WithLabNameOnly("my-lab"),
	)
	if err != nil {
		t.Fatal(err)
	}
	// The destroy path for --name without topology file populates Config.Name
	// and leaves TopologyLabDir empty, exercising the inference branch.
	if got := c.TopoPaths.TopologyLabDir(); got != "" {
		t.Fatalf("TopologyLabDir = %q, want empty for lab-name-only init", got)
	}

	if err := c.destroyLabDirs(
		context.Background(),
		map[string]string{},
		false,
		map[string]bool{},
	); err != nil {
		t.Fatalf("destroyLabDirs failed: %v", err)
	}
	if _, err := os.Stat(expected); !os.IsNotExist(err) {
		t.Fatalf("expected env-based lab dir %q to be removed, stat: %v", expected, err)
	}
	if _, err := os.Stat(unrelated); err != nil {
		t.Fatalf("unrelated dir %q must not be removed: %v", unrelated, err)
	}
}

// mgmtResolveBehavior configures the fake runtime the management network resolution
// tests register under the "mgmtresolvetest" name.
type mgmtResolveBehavior struct {
	// checkable lets the fake implement the MgmtNetworkChecker and MgmtBridgeResolver
	// interfaces.
	checkable bool
	// networkExists is what MgmtNetworkExists and ResolveMgmtBridge report when
	// checkable is set.
	networkExists bool
	// failCreateNet makes CreateNet return an error, so a call to it is observable
	// through the test failing instead of silently creating a network.
	failCreateNet bool
}

var mgmtResolveRuntimeBehavior atomic.Pointer[mgmtResolveBehavior]

// mgmtResolveRuntimeStats aggregates the calls every fake instance of one test makes.
type mgmtResolveRuntimeStats struct {
	createNetCalls atomic.Int32
	existsCalls    atomic.Int32
	resolveCalls   atomic.Int32
}

var mgmtResolveRuntimeStatsPtr atomic.Pointer[mgmtResolveRuntimeStats]

var registerMgmtResolveRuntimeOnce sync.Once

func registerMgmtResolveRuntime() {
	registerMgmtResolveRuntimeOnce.Do(func() {
		clabruntime.Register("mgmtresolvetest", func() clabruntime.ContainerRuntime {
			behavior := mgmtResolveRuntimeBehavior.Load()
			if behavior != nil && behavior.checkable {
				return &fakeMgmtResolveCheckableRuntime{}
			}

			return &fakeMgmtResolveRuntime{}
		})
	})
}

// setMgmtResolveBehavior installs the behavior for one test and resets the call
// bookkeeping the previous test left behind.
func setMgmtResolveBehavior(t *testing.T, behavior *mgmtResolveBehavior) {
	t.Helper()

	mgmtResolveRuntimeStatsPtr.Store(&mgmtResolveRuntimeStats{})
	mgmtResolveRuntimeBehavior.Store(behavior)

	t.Cleanup(func() {
		mgmtResolveRuntimeBehavior.Store(nil)
	})
}

type fakeMgmtResolveRuntime struct {
	clabruntime.ContainerRuntime
	mgmt   *clabtypes.MgmtNet
	config *clabruntime.RuntimeConfig
}

func (f *fakeMgmtResolveRuntime) Init(opts ...clabruntime.RuntimeOption) error {
	for _, opt := range opts {
		opt(f)
	}

	return nil
}

func (f *fakeMgmtResolveRuntime) WithConfig(cfg *clabruntime.RuntimeConfig) { f.config = cfg }

func (f *fakeMgmtResolveRuntime) WithMgmtNet(mgmt *clabtypes.MgmtNet) { f.mgmt = mgmt }

func (f *fakeMgmtResolveRuntime) Mgmt() *clabtypes.MgmtNet { return f.mgmt }

func (*fakeMgmtResolveRuntime) GetName() string { return "mgmtresolvetest" }

func (f *fakeMgmtResolveRuntime) Config() clabruntime.RuntimeConfig {
	if f.config == nil {
		return clabruntime.RuntimeConfig{}
	}

	return *f.config
}

func (*fakeMgmtResolveRuntime) GetRuntimeSocket() (string, error) { return "", nil }

func (f *fakeMgmtResolveRuntime) CreateNet(
	context.Context,
	...clabruntime.NetworkCreateOptions,
) error {
	stats := mgmtResolveRuntimeStatsPtr.Load()
	if stats != nil {
		stats.createNetCalls.Add(1)
	}

	behavior := mgmtResolveRuntimeBehavior.Load()
	if behavior != nil && behavior.failCreateNet {
		return errors.New("synthetic network creation failure")
	}

	// the real runtimes resolve the bridge of an existing network; mimic it so the
	// test can observe that destroy kept the resolution step
	if f.mgmt != nil && f.mgmt.Bridge == "" {
		f.mgmt.Bridge = "br-fake"
	}

	return nil
}

// fakeMgmtResolveCheckableRuntime is the variant of the fake runtime that implements
// the MgmtNetworkChecker interface.
type fakeMgmtResolveCheckableRuntime struct {
	fakeMgmtResolveRuntime
}

// ForMgmtNet binds a copy of the fake to another management network, so the fake
// supports the multiple management networks of a topology.
func (f *fakeMgmtResolveCheckableRuntime) ForMgmtNet(
	m *clabtypes.MgmtNet,
) clabruntime.ContainerRuntime {
	c := *f
	c.mgmt = m
	return &c
}

func (*fakeMgmtResolveCheckableRuntime) MgmtNetworkExists(context.Context) (bool, error) {
	stats := mgmtResolveRuntimeStatsPtr.Load()
	if stats != nil {
		stats.existsCalls.Add(1)
	}

	behavior := mgmtResolveRuntimeBehavior.Load()
	if behavior == nil {
		return false, nil
	}

	return behavior.networkExists, nil
}

func (f *fakeMgmtResolveCheckableRuntime) ResolveMgmtBridge(context.Context) error {
	stats := mgmtResolveRuntimeStatsPtr.Load()
	if stats != nil {
		stats.resolveCalls.Add(1)
	}

	behavior := mgmtResolveRuntimeBehavior.Load()
	if behavior != nil && behavior.networkExists && f.mgmt.Bridge == "" {
		f.mgmt.Bridge = "br-fake"
	}

	return nil
}

// TestMakeCopyForDestroySkipsMissingMgmtNetworks reproduces issue 3466: destroying a
// lab that was deployed with a management network override must not fail because the
// topology's default network does not exist and its default subnets are taken by the
// overridden network.
func TestMakeCopyForDestroySkipsMissingMgmtNetworks(t *testing.T) {
	registerMgmtResolveRuntime()

	topo := writeDestroyTestTopology(t, "ovr")

	for _, tc := range []struct {
		name          string
		checkable     bool
		networkExists bool
		failCreateNet bool
		wantExists    bool
		wantCreateNet bool
	}{
		{
			name:          "missing network is skipped",
			checkable:     true,
			networkExists: false,
			failCreateNet: true,
			wantExists:    true,
			wantCreateNet: false,
		},
		{
			name:          "existing network is resolved",
			checkable:     true,
			networkExists: true,
			failCreateNet: false,
			wantExists:    true,
			wantCreateNet: true,
		},
		{
			name:          "runtime without an existence check keeps creating",
			checkable:     false,
			failCreateNet: false,
			wantExists:    false,
			wantCreateNet: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setMgmtResolveBehavior(t, &mgmtResolveBehavior{
				checkable:     tc.checkable,
				networkExists: tc.networkExists,
				failCreateNet: tc.failCreateNet,
			})

			c, err := NewContainerLab(
				WithTimeout(time.Minute),
				WithTopoPath(topo, nil),
				WithRuntime("mgmtresolvetest", &clabruntime.RuntimeConfig{}),
				WithSkippedBindsPathsCheck(),
			)
			if err != nil {
				t.Fatal(err)
			}

			cc, err := c.makeCopyForDestroy(
				context.Background(), topo, "", *NewDestroyOptions())
			if err != nil {
				t.Fatalf("makeCopyForDestroy failed: %v", err)
			}

			stats := mgmtResolveRuntimeStatsPtr.Load()
			if got := stats.existsCalls.Load(); got != int32(boolToInt(tc.wantExists)) {
				t.Fatalf("MgmtNetworkExists calls = %d, want %t", got, tc.wantExists)
			}
			if got := stats.createNetCalls.Load(); got != int32(boolToInt(tc.wantCreateNet)) {
				t.Fatalf("CreateNet calls = %d, want %t", got, tc.wantCreateNet)
			}

			if tc.checkable && tc.networkExists && cc.Config.Mgmt.Bridge == "" {
				t.Fatal("existing network did not populate the management bridge name")
			}
		})
	}
}

// TestMakeCopyForDestroyIgnoresMgmtNetLinkChecks verifies that a lab can be destroyed
// after its topology dropped a management network a mgmt-net link still selects.
func TestMakeCopyForDestroyIgnoresMgmtNetLinkChecks(t *testing.T) {
	registerMgmtResolveRuntime()
	setMgmtResolveBehavior(t, &mgmtResolveBehavior{checkable: true, failCreateNet: true})

	topo := writeTopo(t, `
name: mgmtnet-dropped
mgmt:
  - network: mgmtnet-dropped-a
topology:
  nodes:
    n1:
      kind: linux
      image: alpine
  links:
    - type: mgmt-net
      network: mgmtnet-dropped-b
      endpoint:
        node: n1
        interface: eth1
      host-interface: n1-eth1
`)

	if _, err := NewContainerLab(WithTopoPath(topo, nil)); err == nil {
		t.Fatal("topology with an undefined mgmt-net link network was accepted")
	}

	c, err := NewContainerLab(
		WithTimeout(time.Minute),
		WithSkippedMgmtNetLinksCheck(),
		WithTopoPath(topo, nil),
		WithRuntime("mgmtresolvetest", &clabruntime.RuntimeConfig{}),
		WithSkippedBindsPathsCheck(),
	)
	if err != nil {
		t.Fatal(err)
	}

	cc, err := c.makeCopyForDestroy(context.Background(), topo, "", *NewDestroyOptions())
	if err != nil {
		t.Fatalf("makeCopyForDestroy failed: %v", err)
	}
	// the mgmt-net link nodes are shared by the package, release their endpoints
	t.Cleanup(cc.resetResolvedLinks)
}

// TestMakeCopyForDestroyKeepsTopologyEnv verifies that the destroy copy expands the topology
// with the env vars the lab was deployed with, not with the process environment.
func TestMakeCopyForDestroyKeepsTopologyEnv(t *testing.T) {
	tests := map[string]ClabOption{
		"topology_env":      WithTopologyEnv([]string{"LAB_SUFFIX=given"}),
		"topology_file_env": WithTopologyFileEnv([]string{"LAB_SUFFIX=given"}),
	}

	for name, envOpt := range tests {
		t.Run(name, func(t *testing.T) {
			registerMgmtResolveRuntime()
			setMgmtResolveBehavior(t, &mgmtResolveBehavior{})
			t.Setenv("LAB_SUFFIX", "process")

			topo := writeTopo(t, `
name: env-${LAB_SUFFIX:=unset}
topology:
  nodes:
    n1:
      kind: linux
      image: alpine
`)

			c, err := NewContainerLab(
				WithTimeout(time.Minute),
				envOpt,
				WithTopoPath(topo, nil),
				WithRuntime("mgmtresolvetest", &clabruntime.RuntimeConfig{}),
				WithSkippedBindsPathsCheck(),
			)
			if err != nil {
				t.Fatal(err)
			}

			cc, err := c.makeCopyForDestroy(context.Background(), topo, "", *NewDestroyOptions())
			if err != nil {
				t.Fatalf("makeCopyForDestroy failed: %v", err)
			}

			if d := cmp.Diff("env-given", cc.Config.Name); d != "" {
				t.Fatalf("lab name mismatch (-want +got):\n%s", d)
			}
		})
	}
}

func boolToInt(b bool) int {
	if b {
		return 1
	}

	return 0
}
