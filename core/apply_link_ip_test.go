package core

import (
	"context"
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"testing"

	"github.com/containernetworking/plugins/pkg/ns"
	clabcert "github.com/srl-labs/containerlab/cert"
	clabconstants "github.com/srl-labs/containerlab/constants"
	clablinks "github.com/srl-labs/containerlab/links"
	clabmocksmockruntime "github.com/srl-labs/containerlab/mocks/mockruntime"
	clabnodes "github.com/srl-labs/containerlab/nodes"
	clabruntime "github.com/srl-labs/containerlab/runtime"
	clabruntimedocker "github.com/srl-labs/containerlab/runtime/docker"
	clabtypes "github.com/srl-labs/containerlab/types"
	clabutils "github.com/srl-labs/containerlab/utils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
)

type fakePlainNode struct {
	clabnodes.DefaultNode
}

func (*fakePlainNode) Init(*clabtypes.NodeConfig, ...clabnodes.NodeOption) error {
	return nil
}

type fakeLinkIPReconcilerNode struct {
	clabnodes.DefaultNode
	called bool
	prev   map[string]clablinks.EndpointIPs
	err    error
	action clabtypes.TopologyDiffAction
}

func (*fakeLinkIPReconcilerNode) Init(*clabtypes.NodeConfig, ...clabnodes.NodeOption) error {
	return nil
}

func (f *fakeLinkIPReconcilerNode) ReconcileLinkIPs(
	_ context.Context,
	prev map[string]clablinks.EndpointIPs,
) error {
	f.called = true
	f.prev = prev
	return f.err
}

func (*fakeLinkIPReconcilerNode) CheckDeploymentConditions(context.Context) error {
	return nil
}

func (*fakeLinkIPReconcilerNode) ComputeDiff(
	*clabtypes.NodeConfig,
	*clabtypes.NodeConfig,
) *clabtypes.TopologyDiff {
	return &clabtypes.TopologyDiff{}
}

func (f *fakeLinkIPReconcilerNode) GetReconcilePlan(
	context.Context,
	*clabtypes.TopologyDiff,
) (*clabnodes.ReconcileResult, error) {
	action := f.action
	if action == "" {
		action = clabtypes.TopologyDiffActionNone
	}
	return &clabnodes.ReconcileResult{Action: action}, nil
}

func (f *fakeLinkIPReconcilerNode) Reconcile(
	context.Context,
	*clabtypes.TopologyDiff,
) (*clabnodes.ReconcileResult, error) {
	action := f.action
	if action == "" {
		action = clabtypes.TopologyDiffActionNone
	}
	return &clabnodes.ReconcileResult{Action: action}, nil
}

func (*fakeLinkIPReconcilerNode) GetContainerStatus(context.Context) clabruntime.ContainerStatus {
	return clabruntime.Running
}

func (*fakeLinkIPReconcilerNode) ExecFunction(context.Context, func(ns.NetNS) error) error {
	return nil
}

func TestReconcileApplyLinkIPs(t *testing.T) {
	makeNode := func(name string) *fakeLinkIPReconcilerNode {
		n := &fakeLinkIPReconcilerNode{}
		n.DefaultNode = *clabnodes.NewDefaultNode(n)
		n.Cfg = &clabtypes.NodeConfig{ShortName: name}
		return n
	}

	plan := &applyPlan{
		state: &LabState{
			Topology: &clabtypes.Topology{
				Links: []*clablinks.LinkDefinition{
					{
						Type: string(clablinks.LinkTypeVEth),
						Link: &clablinks.LinkVEthRaw{
							Endpoints: []*clablinks.EndpointRaw{
								{
									Node: "l1", Iface: "eth1",
									IPv4: "192.168.0.1/24", IPv6: "2001:db8::1/64",
								},
								{Node: "l2", Iface: "eth1", IPv4: "192.168.0.2/24"},
							},
						},
					},
				},
			},
		},
	}

	t.Run("skips when skipPostDeploy is true", func(t *testing.T) {
		n1 := makeNode("l1")
		c := &CLab{Nodes: map[string]clabnodes.Node{"l1": n1}}

		require.NoError(t, c.reconcileApplyLinkIPs(context.Background(), plan, true))
		assert.False(t, n1.called)
	})

	t.Run("passes previous declared endpoint IPs per node", func(t *testing.T) {
		n1 := makeNode("l1")
		n2 := makeNode("l2")
		c := &CLab{Nodes: map[string]clabnodes.Node{"l1": n1, "l2": n2}}

		require.NoError(t, c.reconcileApplyLinkIPs(context.Background(), plan, false))
		assert.True(t, n1.called)
		assert.True(t, n2.called)
		assert.Equal(t, map[string]clablinks.EndpointIPs{
			"eth1": {
				IPv4: netip.MustParsePrefix("192.168.0.1/24"),
				IPv6: netip.MustParsePrefix("2001:db8::1/64"),
			},
		}, n1.prev)
		assert.Equal(t, map[string]clablinks.EndpointIPs{
			"eth1": {
				IPv4: netip.MustParsePrefix("192.168.0.2/24"),
			},
		}, n2.prev)
	})

	t.Run("skips non-reconciler nodes and aggregates errors", func(t *testing.T) {
		n1 := makeNode("l1")
		n1.err = errors.New("reconcile boom")

		plain := &fakePlainNode{}
		plain.DefaultNode = *clabnodes.NewDefaultNode(plain)
		plain.Cfg = &clabtypes.NodeConfig{ShortName: "other"}

		c := &CLab{
			Nodes: map[string]clabnodes.Node{
				"l1":    n1,
				"other": plain,
			},
		}

		err := c.reconcileApplyLinkIPs(context.Background(), nil, false)
		require.Error(t, err)
		assert.ErrorContains(t, err, "reconcile boom")
		assert.True(t, n1.called)
		assert.Nil(t, n1.prev)
	})
}

func TestApplyPropagatesLinkIPReconcileErrors(t *testing.T) {
	tests := []struct {
		name   string
		action clabtypes.TopologyDiffAction
	}{
		{name: "noop apply path", action: clabtypes.TopologyDiffActionNone},
		{name: "active apply path", action: clabtypes.TopologyDiffActionRestart},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if tc.action != clabtypes.TopologyDiffActionNone {
				for _, module := range []string{"ip_tables", "ip6_tables"} {
					loaded, err := clabutils.IsKernelModuleLoaded(module)
					if err != nil || !loaded {
						t.Skipf(
							"active apply requires kernel module %s: loaded=%t, err=%v",
							module,
							loaded,
							err,
						)
					}
				}
			}

			ctrl := gomock.NewController(t)
			mockRuntime := clabmocksmockruntime.NewMockContainerRuntime(ctrl)

			labDir := t.TempDir()
			topoFile := filepath.Join(labDir, "apply-ip.clab.yml")
			require.NoError(t, os.WriteFile(topoFile, []byte("name: apply-ip\n"), 0o644))
			topoPaths, err := clabtypes.NewTopoPaths(topoFile, nil)
			require.NoError(t, err)
			require.NoError(t, topoPaths.SetLabDir(labDir))

			node := &fakeLinkIPReconcilerNode{
				action: tc.action,
				err:    errors.New("link ip failed"),
			}
			node.DefaultNode = *clabnodes.NewDefaultNode(node)
			node.Cfg = &clabtypes.NodeConfig{
				ShortName: "n1",
				LongName:  "clab-apply-ip-n1",
				LabDir:    filepath.Join(labDir, "n1"),
				Labels:    map[string]string{},
			}
			node.Runtime = mockRuntime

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
			if tc.action != clabtypes.TopologyDiffActionNone {
				mockRuntime.EXPECT().Mgmt().Return(&clabtypes.MgmtNet{}).AnyTimes()
				mockRuntime.EXPECT().CreateNet(gomock.Any()).Return(nil).AnyTimes()
				mockRuntime.EXPECT().
					NetworkAddresses(gomock.Any(), gomock.Any()).
					Return(nil, nil).
					AnyTimes()
			}

			topo := clabtypes.NewTopology()
			topo.Nodes["n1"] = &clabtypes.NodeDefinition{Kind: "linux", Image: "alpine:3"}

			c := &CLab{
				Config: &Config{
					Name:     "apply-ip",
					Mgmt:     &clabtypes.MgmtNet{},
					Topology: topo,
				},
				Cert:      &clabcert.Cert{},
				TopoPaths: topoPaths,
				Nodes:     map[string]clabnodes.Node{"n1": node},
				Links:     map[int]clablinks.Link{},
				Runtimes: map[string]clabruntime.ContainerRuntime{
					clabruntimedocker.RuntimeName: mockRuntime,
				},
				globalRuntimeName: clabruntimedocker.RuntimeName,
			}

			_, err = c.Apply(context.Background(), &ApplyOptions{
				skipLabDirFileACLs: true,
			})
			require.Error(t, err)
			assert.ErrorContains(t, err, "link ip failed")
			assert.True(t, node.called)
		})
	}
}
