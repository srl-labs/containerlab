package core

import (
	"context"
	"net/netip"
	"testing"

	clablinks "github.com/srl-labs/containerlab/links"
	clabnodes "github.com/srl-labs/containerlab/nodes"
	clabtypes "github.com/srl-labs/containerlab/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fakeLinkIPReconcilerNode struct {
	clabnodes.DefaultNode
	called bool
	prev   map[string]clablinks.EndpointIPs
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
						Type: string(clablinks.LinkTypeBrief),
						Link: &clablinks.LinkBriefRaw{
							Endpoints: []string{"l1:eth1", "l2:eth1"},
							LinkCommonParams: clablinks.LinkCommonParams{
								IPv4: []string{"192.168.0.1/24", "192.168.0.2/24"},
								IPv6: []string{"2001:db8::1/64"},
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
}
