package linux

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

func TestLinuxLinkApplyMode(t *testing.T) {
	if got := (&linux{}).LinkApplyMode(context.Background()); got != clabnodes.LinkApplyModeLive {
		t.Fatalf("LinkApplyMode() = %q, want %q", got, clabnodes.LinkApplyModeLive)
	}
}

func TestPlanLinkIPChanges(t *testing.T) {
	v4Old := netip.MustParsePrefix("192.168.0.1/24")
	v4New := netip.MustParsePrefix("192.168.1.1/24")
	v6Old := netip.MustParsePrefix("2001:db8::1/64")
	v6New := netip.MustParsePrefix("2001:db8:1::1/64")

	endpoints := []clablinks.Endpoint{
		// unchanged IPv4, changed IPv6
		clablinks.NewEndpointVeth(
			&clablinks.EndpointGeneric{IfaceName: "eth1", IPv4: v4Old, IPv6: v6New},
		),
		// IPv4 removed, IPv6 unset
		clablinks.NewEndpointVeth(&clablinks.EndpointGeneric{IfaceName: "eth2"}),
		// newly added IPv4 only
		clablinks.NewEndpointVeth(&clablinks.EndpointGeneric{IfaceName: "eth3", IPv4: v4New}),
		// no previous or desired IPs -> omitted
		clablinks.NewEndpointVeth(&clablinks.EndpointGeneric{IfaceName: "eth4"}),
	}

	prev := map[string]clablinks.EndpointIPs{
		"eth1": {IPv4: v4Old, IPv6: v6Old},
		"eth2": {IPv4: v4Old},
	}

	ops := planLinkIPChanges(endpoints, prev)
	require.Len(t, ops, 3)

	assert.Equal(t, linkIPOp{
		iface: "eth1",
		del:   []netip.Prefix{v6Old},
		add:   []netip.Prefix{v4Old, v6New},
	}, ops[0])

	assert.Equal(t, linkIPOp{
		iface: "eth2",
		del:   []netip.Prefix{v4Old},
	}, ops[1])

	assert.Equal(t, linkIPOp{
		iface: "eth3",
		add:   []netip.Prefix{v4New},
	}, ops[2])
}

func TestPrefixToNetlinkAddr(t *testing.T) {
	tests := []string{
		"192.168.0.1/24",
		"10.0.0.1/31",
		"10.0.0.1/32",
		"2001:db8::1/64",
		"2001:db8::1/127",
		"2001:db8::1/128",
	}

	for _, cidr := range tests {
		p := netip.MustParsePrefix(cidr)
		addr := prefixToNetlinkAddr(p)
		require.NotNil(t, addr)
		require.NotNil(t, addr.IPNet)
		assert.Equal(t, cidr, addr.IPNet.String())
	}
}

func TestReconcileLinkIPsNoOpWithoutDeclaredIPs(t *testing.T) {
	n := &linux{}
	require.NoError(t, n.Init(&clabtypes.NodeConfig{
		ShortName: "l1",
		LongName:  "clab-test-l1",
		Kind:      "linux",
		Sysctls:   map[string]string{},
	}))
	require.NoError(
		t,
		n.AddEndpoint(clablinks.NewEndpointVeth(&clablinks.EndpointGeneric{IfaceName: "eth1"})),
	)

	// Must return nil without attempting to open a container netns.
	require.NoError(t, n.ReconcileLinkIPs(context.Background(), nil))
}
