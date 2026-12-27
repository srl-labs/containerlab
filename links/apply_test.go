package links

import (
	"context"
	"sort"
	"strings"
	"testing"

	"github.com/vishvananda/netlink"
)

func TestRuntimeEndpointsForMacVlanExcludesParent(t *testing.T) {
	t.Parallel()

	node := newFakeNode("n1")
	host := newFakeNode("host")
	link := &LinkMacVlan{
		HostEndpoint: NewEndpointMacVlan(NewEndpointGeneric(host, "eth0", nil)),
		NodeEndpoint: NewEndpointVeth(NewEndpointGeneric(node, "eth1", nil)),
	}

	endpoints := RuntimeEndpoints(link)
	if len(endpoints) != 1 {
		t.Fatalf("expected one runtime endpoint, got %d", len(endpoints))
	}
	if got := endpoints[0].GetNode().
		GetShortName() +
		":" + endpoints[0].GetIfaceName(); got != "n1:eth1" {
		t.Fatalf("unexpected runtime endpoint %q", got)
	}
}

func TestRuntimeEndpointsForVxlanStitchedIncludesUnderlyingObjects(t *testing.T) {
	t.Parallel()

	node := newFakeNode("n1")
	host := newFakeNode("host")
	veth := &applyRuntimeFakeLink{}
	nodeEp := NewEndpointVeth(NewEndpointGeneric(node, "eth1", veth))
	hostEp := NewEndpointHost(NewEndpointGeneric(host, "ve-n1_eth1", veth))
	veth.endpoints = []Endpoint{nodeEp, hostEp}

	vxlan := &LinkVxlan{
		localEndpoint:  NewEndpointVeth(NewEndpointGeneric(host, "vx-n1_eth1", nil)),
		remoteEndpoint: NewEndpointVxlan(host, nil),
	}
	link := NewVxlanStitched(vxlan, veth, hostEp)

	if got := endpointTokens(
		RuntimeEndpoints(link),
	); got != "host:ve-n1_eth1,host:vx-n1_eth1,n1:eth1" {
		t.Fatalf("unexpected runtime endpoints %q", got)
	}
}

func TestEndpointByInterfaceName(t *testing.T) {
	t.Parallel()

	node := newFakeNode("n1")
	host := newFakeNode("host")
	nodeEp := NewEndpointVeth(NewEndpointGeneric(node, "eth1", nil))
	hostEp := NewEndpointHost(NewEndpointGeneric(host, "ve-n1_eth1", nil))

	got, ok := endpointByInterfaceName([]Endpoint{nodeEp, nil, hostEp}, "ve-n1_eth1")
	if !ok {
		t.Fatal("expected endpoint to be found")
	}
	if got != hostEp {
		t.Fatalf("unexpected endpoint %v", got)
	}

	if _, ok := endpointByInterfaceName([]Endpoint{nodeEp, hostEp}, "missing"); ok {
		t.Fatal("expected missing endpoint not to be found")
	}
}

func TestHasOwnershipAltNameForScopesOwnershipToLogicalEndpoint(t *testing.T) {
	t.Parallel()

	link := &netlink.Dummy{
		LinkAttrs: netlink.LinkAttrs{
			Name: "eth1",
			AltNames: []string{
				ownershipAltNameFor("bridge-a", "eth1"),
				ownershipAltNameFor("bridge-b", "eth2"),
			},
		},
	}

	if !HasOwnershipAltNameFor(link, "bridge-a", "eth1") {
		t.Fatal("expected exact logical endpoint ownership marker")
	}
	if HasOwnershipAltNameFor(link, "bridge-a", "eth2") {
		t.Fatal("did not expect another interface to match the marker")
	}
	if HasOwnershipAltNameFor(link, "bridge-b", "eth1") {
		t.Fatal("did not expect another node to match the marker")
	}
}

type applyRuntimeFakeLink struct {
	endpoints []Endpoint
}

func (*applyRuntimeFakeLink) Deploy(context.Context, Endpoint) error {
	return nil
}

func (*applyRuntimeFakeLink) PostDeploy(context.Context) error {
	return nil
}

func (*applyRuntimeFakeLink) Remove(context.Context) error {
	return nil
}

func (*applyRuntimeFakeLink) GetType() LinkType {
	return LinkTypeVEth
}

func (l *applyRuntimeFakeLink) GetEndpoints() []Endpoint {
	return l.endpoints
}

func (l *applyRuntimeFakeLink) GetRuntimeEndpoints() []Endpoint {
	return l.endpoints
}

func (*applyRuntimeFakeLink) GetMTU() int {
	return 0
}

func (*applyRuntimeFakeLink) GetVars() map[string]any {
	return nil
}

func endpointTokens(endpoints []Endpoint) string {
	tokens := make([]string, 0, len(endpoints))
	for _, ep := range endpoints {
		if ep == nil {
			continue
		}
		token := endpointToken(ep)
		if token == "" {
			continue
		}
		tokens = append(tokens, token)
	}
	sort.Strings(tokens)
	return strings.Join(tokens, ",")
}

func endpointToken(ep Endpoint) string {
	if ep == nil || ep.GetNode() == nil || ep.GetIfaceName() == "" {
		return ""
	}
	nodeName := ep.GetNode().GetShortName()
	if ep.IsNodeless() && ep.GetNode().GetLinkEndpointType() == LinkEndpointTypeBridge {
		nodeName = "mgmt-net"
	}
	return nodeName + ":" + ep.GetIfaceName()
}

func TestOwnershipAltNameForMgmtNetEndpointIsNetworkIndependent(t *testing.T) {
	t.Parallel()

	defaultNode := &mgmtBridgeLinkNode{GenericLinkNode: GenericLinkNode{shortname: "br-default"}}
	labNode := &mgmtBridgeLinkNode{GenericLinkNode: GenericLinkNode{shortname: "br-lab"}}

	want := ownershipAltNameFor(mgmtNetOwnerName, "srl1_e1-1")
	for _, node := range []*mgmtBridgeLinkNode{defaultNode, labNode} {
		ep := NewEndpointBridge(NewEndpointGeneric(node, "srl1_e1-1", nil), true)
		if got := ownershipAltName(ep); got != want {
			t.Fatalf("bridge %q: got ownership altname %q, want %q", node.shortname, got, want)
		}
	}
}

func TestIsOwnedByMgmtNetNode(t *testing.T) {
	t.Parallel()

	node := &mgmtBridgeLinkNode{GenericLinkNode: GenericLinkNode{shortname: "br-lab"}}

	tests := map[string]struct {
		altName string
		want    bool
	}{
		"stable owner name": {
			altName: ownershipAltNameFor(mgmtNetOwnerName, "srl1_e1-1"),
			want:    true,
		},
		"legacy bridge owner name": {
			altName: ownershipAltNameFor("br-lab", "srl1_e1-1"),
			want:    true,
		},
		"other bridge owner name": {
			altName: ownershipAltNameFor("br-other", "srl1_e1-1"),
			want:    false,
		},
		"other interface": {
			altName: ownershipAltNameFor(mgmtNetOwnerName, "srl1_e1-2"),
			want:    false,
		},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			link := &netlink.Dummy{
				LinkAttrs: netlink.LinkAttrs{
					Name:     "srl1_e1-1",
					AltNames: []string{tt.altName},
				},
			}

			got := isOwnedBy(link, node, ownershipName(node), "srl1_e1-1", false)
			if got != tt.want {
				t.Fatalf("got %t, want %t", got, tt.want)
			}
		})
	}
}

func TestIsOwnedByIgnoresLegacyNameForRegularNodes(t *testing.T) {
	t.Parallel()

	link := &netlink.Dummy{
		LinkAttrs: netlink.LinkAttrs{
			Name:     "eth1",
			AltNames: []string{ownershipAltNameFor("n1", "eth1")},
		},
	}

	if isOwnedBy(link, newFakeNode("n1"), mgmtNetOwnerName, "eth1", false) {
		t.Fatal("did not expect a regular node marker to satisfy the mgmt-net owner")
	}
	if !isOwnedBy(link, newFakeNode("n1"), "n1", "eth1", false) {
		t.Fatal("expected the node marker to satisfy its own owner")
	}
}

func TestOwnedEndpointName(t *testing.T) {
	t.Parallel()

	host := newFakeNode("host")
	longName := "vx-some_very_long_node_name_l1_e1-1"
	endpointNames := map[string]struct{}{"ve-l2_eth1": {}, longName: {}}

	tests := map[string]struct {
		link      netlink.Link
		wantName  string
		wantOwned bool
	}{
		"kernel name is the endpoint name": {
			link: &netlink.Dummy{LinkAttrs: netlink.LinkAttrs{
				Name:     "ve-l2_eth1",
				AltNames: []string{ownershipAltNameFor("host", "ve-l2_eth1")},
			}},
			wantName:  "ve-l2_eth1",
			wantOwned: true,
		},
		"endpoint name is not a valid kernel name": {
			link: &netlink.Dummy{LinkAttrs: netlink.LinkAttrs{
				Name:     "clab-e343f5c9",
				AltNames: []string{longName, ownershipAltNameFor("host", longName)},
			}},
			wantName:  longName,
			wantOwned: true,
		},
		"marker of an endpoint that is not listed": {
			link: &netlink.Dummy{LinkAttrs: netlink.LinkAttrs{
				Name:     "clab-16a4d39f",
				AltNames: []string{ownershipAltNameFor("host", "vx-other_lab_node_e1-1")},
			}},
		},
		"marker of another owner": {
			link: &netlink.Dummy{LinkAttrs: netlink.LinkAttrs{
				Name:     "clab-6828102c",
				AltNames: []string{longName, ownershipAltNameFor("n1", longName)},
			}},
		},
		"no marker": {
			link: &netlink.Dummy{LinkAttrs: netlink.LinkAttrs{Name: "ve-l2_eth1"}},
		},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			gotName, gotOwned := newEndpointOwnership(host, "host", endpointNames, nil).
				endpointName(tt.link)
			if gotName != tt.wantName || gotOwned != tt.wantOwned {
				t.Fatalf(
					"endpointName() = (%q, %t), want (%q, %t)",
					gotName, gotOwned, tt.wantName, tt.wantOwned,
				)
			}
		})
	}
}
