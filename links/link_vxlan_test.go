package links

import (
	"net"
	"testing"

	"github.com/vishvananda/netlink"
)

func TestResolveVxlanNodeFilter(t *testing.T) {
	for _, linkType := range []LinkType{LinkTypeVxlan, LinkTypeVxlanStitch} {
		r := &LinkVxlanRaw{
			LinkType:        linkType,
			Remote:          "192.0.2.1",
			VNI:             7,
			ParentInterface: "eth0",
			Endpoint:        EndpointRaw{Node: "b", Iface: "eth1"},
		}
		params := &ResolveParams{
			Nodes: map[string]Node{
				"a":    newFakeNode("a"),
				"b":    newFakeNode("b"),
				"host": GetHostLinkNode(),
			},
			NodesFilter: []string{"a"},
		}

		if link, err := r.Resolve(params); err != nil || link != nil {
			t.Errorf("%s with b left out = (%v, %v), want (nil, nil)", linkType, link, err)
		}

		params.NodesFilter = []string{"a", "b"}
		if link, err := r.Resolve(params); err != nil || link == nil {
			t.Errorf("%s with b selected = (%v, %v), want a link", linkType, link, err)
		}
	}
}

func TestResolveVxlanStitchedSanitizesHostIfaceNames(t *testing.T) {
	tests := []struct {
		name      string
		iface     string
		overwrite string
		wantVx    string
		wantVe    string
	}{
		{
			name:   "plain interface name",
			iface:  "eth1",
			wantVx: "vx-d1_eth1",
			wantVe: "ve-d1_eth1",
		},
		{
			name:   "interface name with slashes",
			iface:  "1/1/c3/1",
			wantVx: "vx-d1_1-1-c3-1",
			wantVe: "ve-d1_1-1-c3-1",
		},
		{
			name:      "overwritten interface name",
			iface:     "1/1/c3/1",
			overwrite: "eth9",
			wantVx:    "vx-eth9",
			wantVe:    "eth9",
		},
		{
			name:      "overwritten interface name with slashes",
			iface:     "1/1/c3/1",
			overwrite: "a/b",
			wantVx:    "vx-a-b",
			wantVe:    "a-b",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := &LinkVxlanRaw{
				LinkType: LinkTypeVxlanStitch,
				Remote:   "192.0.2.1",
				VNI:      7,
				// set explicitly to skip the host route lookup for the remote address
				ParentInterface: "eth0",
				Endpoint:        EndpointRaw{Node: "d1", Iface: tt.iface},
			}

			params := &ResolveParams{
				Nodes: map[string]Node{
					"d1":   newFakeNode("d1"),
					"host": GetHostLinkNode(),
				},
				VxlanIfaceNameOverwrite: tt.overwrite,
			}

			vxs, err := r.ResolveStitched(params)
			if err != nil {
				t.Fatalf("ResolveStitched() error = %v", err)
			}

			if got := vxs.vxlanLink.localEndpoint.GetIfaceName(); got != tt.wantVx {
				t.Errorf("vxlan host iface = %q, want %q", got, tt.wantVx)
			}
			if got := vxs.vethStitchEp.GetIfaceName(); got != tt.wantVe {
				t.Errorf("veth host iface = %q, want %q", got, tt.wantVe)
			}
		})
	}
}

func TestResolveVxlanStitchedNodeMAC(t *testing.T) {
	const wantMAC = "02:00:00:00:00:07"

	node := newFakeNode("d1")
	r := &LinkVxlanRaw{
		LinkType: LinkTypeVxlanStitch,
		Remote:   "192.0.2.1",
		VNI:      7,
		// Set explicitly to skip the host route lookup.
		ParentInterface: "eth0",
		Endpoint:        EndpointRaw{Node: "d1", Iface: "eth1", MAC: wantMAC},
	}

	vxs, err := r.ResolveStitched(&ResolveParams{
		Nodes: map[string]Node{
			"d1":   node,
			"host": GetHostLinkNode(),
		},
	})
	if err != nil {
		t.Fatalf("ResolveStitched() error = %v", err)
	}

	nodeEp, ok := endpointByInterfaceName(node.GetEndpoints(), "eth1")
	if !ok {
		t.Fatal("missing node endpoint d1:eth1")
	}
	if got := nodeEp.GetMac().String(); got != wantMAC {
		t.Errorf("node endpoint MAC = %q, want %q", got, wantMAC)
	}
	for _, ep := range []Endpoint{vxs.vxlanLink.localEndpoint, vxs.vethStitchEp} {
		if hostMAC := ep.GetMac().String(); hostMAC == "" || hostMAC == wantMAC {
			t.Errorf("host interface %s has MAC %q", ep.GetIfaceName(), hostMAC)
		}
	}
}

func TestVxlanTunnel(t *testing.T) {
	want := VxlanParams{
		VNI:     7,
		Remote:  net.ParseIP("192.0.2.1"),
		DstPort: 14788,
		SrcPort: 5000,
	}

	resolve := func(t *testing.T, linkType LinkType) Link {
		t.Helper()

		r := &LinkVxlanRaw{
			LinkType: linkType,
			Remote:   "192.0.2.1",
			VNI:      7,
			DstPort:  14788,
			SrcPort:  5000,
			// set explicitly to skip the host route lookup for the remote address
			ParentInterface: "eth0",
			Endpoint:        EndpointRaw{Node: "d1", Iface: "eth1"},
		}

		link, err := r.Resolve(&ResolveParams{
			Nodes: map[string]Node{
				"d1":   newFakeNode("d1"),
				"host": GetHostLinkNode(),
			},
		})
		if err != nil {
			t.Fatalf("Resolve() error = %v", err)
		}

		return link
	}

	tests := map[string]struct {
		linkType  LinkType
		wantNode  string
		wantIface string
	}{
		"vxlan":        {linkType: LinkTypeVxlan, wantNode: "d1", wantIface: "eth1"},
		"vxlan-stitch": {linkType: LinkTypeVxlanStitch, wantNode: "host", wantIface: "vx-d1_eth1"},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			ep, got := VxlanTunnel(resolve(t, tt.linkType))
			if ep == nil {
				t.Fatal("VxlanTunnel() returned no endpoint")
			}
			if ep.GetNode().GetShortName() != tt.wantNode || ep.GetIfaceName() != tt.wantIface {
				t.Errorf("endpoint = %s, want %s:%s", ep, tt.wantNode, tt.wantIface)
			}
			if !got.Equal(want) {
				t.Errorf("params = %+v, want %+v", got, want)
			}
		})
	}

	t.Run("not a vxlan link", func(t *testing.T) {
		if ep, _ := VxlanTunnel(NewLinkVEth()); ep != nil {
			t.Errorf("endpoint = %s, want none", ep)
		}
	})
}

func TestVxlanParamsOfMatchesDeployedInterface(t *testing.T) {
	t.Parallel()

	want := VxlanParams{VNI: 7, Remote: net.ParseIP("192.0.2.1"), DstPort: 14788, SrcPort: 5000}

	// the kernel reports an IPv4 remote in its 4-byte form
	live := vxlanParamsOf(&netlink.Vxlan{
		VxlanId:  7,
		Group:    net.IPv4(192, 0, 2, 1).To4(),
		Port:     14788,
		PortLow:  5000,
		PortHigh: 5001,
	})
	if !live.Equal(want) {
		t.Fatalf("params = %+v, want %+v", live, want)
	}

	want6 := VxlanParams{VNI: 7, Remote: net.ParseIP("2001:db8::1")}
	live6 := vxlanParamsOf(&netlink.Vxlan{VxlanId: 7, Group: net.ParseIP("2001:db8::1")})
	if !live6.Equal(want6) {
		t.Fatalf("params = %+v, want %+v", live6, want6)
	}

	changes := map[string]func(*VxlanParams){
		"vni":      func(p *VxlanParams) { p.VNI = 8 },
		"remote":   func(p *VxlanParams) { p.Remote = net.ParseIP("192.0.2.2") },
		"dst port": func(p *VxlanParams) { p.DstPort = 14789 },
		"src port": func(p *VxlanParams) { p.SrcPort = 0 },
	}
	for name, change := range changes {
		changed := want
		change(&changed)
		if live.Equal(changed) {
			t.Errorf("params with changed %s are reported equal", name)
		}
	}
}
