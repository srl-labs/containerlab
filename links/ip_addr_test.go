package links

import (
	"net/netip"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestExtractDeclaredEndpointIPs(t *testing.T) {
	linkDefs := []*LinkDefinition{
		nil,
		{},
		{
			Type: string(LinkTypeBrief),
			Link: &LinkBriefRaw{
				Endpoints: []string{"l1:eth1", "l2:eth1"},
				LinkCommonParams: LinkCommonParams{
					IPv4: []string{"192.168.0.1/24", "192.168.0.2/24"},
					IPv6: []string{"2001:db8::1/64", "2001:db8::2/64"},
				},
			},
		},
		{
			Type: string(LinkTypeBrief),
			Link: &LinkBriefRaw{
				Endpoints: []string{"l1:eth2", "l2:eth2"},
				LinkCommonParams: LinkCommonParams{
					IPv4: []string{"", "192.168.2.2/24"},
				},
			},
		},
		{
			Type: string(LinkTypeVEth),
			Link: &LinkVEthRaw{
				Endpoints: []*EndpointRaw{
					{Node: "l1", Iface: "eth3", IPv4: "10.0.0.1/31", IPv6: "2001:db8:3::1/127"},
					{Node: "l2", Iface: "eth3"},
				},
			},
		},
		{
			Type: string(LinkTypeDummy),
			Link: &LinkDummyRaw{
				Endpoint: &EndpointRaw{Node: "l1", Iface: "eth4", IPv4: "10.10.10.1/32"},
			},
		},
		// invalid brief link (conversion error)
		{
			Type: string(LinkTypeBrief),
			Link: &LinkBriefRaw{
				Endpoints: []string{"invalid-endpoint"},
			},
		},
		// empty node/iface and invalid/mismatched prefixes are ignored
		{
			Type: string(LinkTypeVEth),
			Link: &LinkVEthRaw{
				Endpoints: []*EndpointRaw{
					{Node: "", Iface: "eth9", IPv4: "10.0.0.1/24"},
					{Node: "l1", Iface: "", IPv4: "10.0.0.2/24"},
					{
						Node:  "l1",
						Iface: "eth5",
						IPv4:  "2001:db8::1/64",
						IPv6:  "10.0.0.1/24",
					},
					{
						Node:  "l1",
						Iface: "eth6",
						IPv4:  "not-a-prefix",
						IPv6:  "also-invalid",
					},
				},
			},
		},
	}

	got := ExtractDeclaredEndpointIPs(linkDefs)

	require.Contains(t, got, "l1")
	require.Contains(t, got, "l2")

	assert.Equal(t, EndpointIPs{
		IPv4: netip.MustParsePrefix("192.168.0.1/24"),
		IPv6: netip.MustParsePrefix("2001:db8::1/64"),
	}, got["l1"]["eth1"])
	assert.Equal(t, EndpointIPs{
		IPv4: netip.MustParsePrefix("192.168.0.2/24"),
		IPv6: netip.MustParsePrefix("2001:db8::2/64"),
	}, got["l2"]["eth1"])

	_, l1Eth2Exists := got["l1"]["eth2"]
	assert.False(t, l1Eth2Exists)
	assert.Equal(t, EndpointIPs{
		IPv4: netip.MustParsePrefix("192.168.2.2/24"),
	}, got["l2"]["eth2"])

	assert.Equal(t, EndpointIPs{
		IPv4: netip.MustParsePrefix("10.0.0.1/31"),
		IPv6: netip.MustParsePrefix("2001:db8:3::1/127"),
	}, got["l1"]["eth3"])
	_, l2Eth3Exists := got["l2"]["eth3"]
	assert.False(t, l2Eth3Exists)

	assert.Equal(t, EndpointIPs{
		IPv4: netip.MustParsePrefix("10.10.10.1/32"),
	}, got["l1"]["eth4"])
}
