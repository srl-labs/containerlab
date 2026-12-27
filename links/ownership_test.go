package links

import (
	"context"
	"os"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/containernetworking/plugins/pkg/ns"
	"github.com/vishvananda/netlink"
	"github.com/vishvananda/netns"
)

// sharedNamespaceFakeNode is a node in a namespace that labs share. It runs namespace work in
// the namespace of the calling thread.
type sharedNamespaceFakeNode struct {
	*fakeNode
	lab string
}

func (n *sharedNamespaceFakeNode) OwnershipLab() string {
	return n.lab
}

func (*sharedNamespaceFakeNode) GetLinkEndpointType() LinkEndpointType {
	return LinkEndpointTypeBridge
}

func (*sharedNamespaceFakeNode) ExecFunction(_ context.Context, f func(ns.NetNS) error) error {
	return f(nil)
}

func newSharedNamespaceFakeNode(name, lab string) *sharedNamespaceFakeNode {
	return &sharedNamespaceFakeNode{fakeNode: newFakeNode(name), lab: lab}
}

func sharedBridgeEndpoint(node Node, iface string) *EndpointBridge {
	return NewEndpointBridge(NewEndpointGeneric(node, iface, nil), false)
}

func TestOwnershipAltNameIncludesLabOnSharedNamespaceNodes(t *testing.T) {
	t.Parallel()

	marker := func(lab string) string {
		node := newSharedNamespaceFakeNode("br-shared", lab)
		return ownershipAltName(sharedBridgeEndpoint(node, "p1"))
	}

	unscoped := ownershipAltNameFor("br-shared", "p1")
	if got := marker(""); got != unscoped {
		t.Fatalf("node without a lab: got %q, want the unscoped marker %q", got, unscoped)
	}
	if marker("lab1") == unscoped {
		t.Fatal("expected the lab name to change the marker")
	}
	if marker("lab1") == marker("lab2") {
		t.Fatal("expected labs with a node of the same name to get different markers")
	}
	if !strings.HasPrefix(marker("lab1"), ownershipAltNamePrefix) {
		t.Fatalf("marker %q is missing prefix %q", marker("lab1"), ownershipAltNamePrefix)
	}
}

func TestIsOwnedByScopesSharedNamespaceNodesToLab(t *testing.T) {
	t.Parallel()

	lab1 := newSharedNamespaceFakeNode("br-shared", "lab1")
	lab2 := newSharedNamespaceFakeNode("br-shared", "lab2")

	tests := map[string]struct {
		altNames     []string
		allowLegacy  bool
		wantOwned    bool
		wantOtherLab bool
	}{
		"marker of this lab": {
			altNames:  []string{ownershipAltName(sharedBridgeEndpoint(lab1, "p1"))},
			wantOwned: true,
		},
		"marker of another lab": {
			altNames:     []string{ownershipAltName(sharedBridgeEndpoint(lab2, "p1"))},
			wantOtherLab: true,
		},
		"unscoped marker": {
			altNames: []string{ownershipAltNameFor("br-shared", "p1")},
		},
		"unscoped marker of an interface this lab deployed": {
			altNames:    []string{ownershipAltNameFor("br-shared", "p1")},
			allowLegacy: true,
			wantOwned:   true,
		},
		"no marker": {},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			link := &netlink.Veth{
				LinkAttrs: netlink.LinkAttrs{Name: "p1", AltNames: tt.altNames},
			}

			got := isOwnedBy(link, lab1, "br-shared", "p1", tt.allowLegacy)
			if got != tt.wantOwned {
				t.Fatalf("isOwnedBy: got %t, want %t", got, tt.wantOwned)
			}
			if got := ownedByAnotherLab(link, lab1, "p1"); got != tt.wantOtherLab {
				t.Fatalf("ownedByAnotherLab: got %t, want %t", got, tt.wantOtherLab)
			}
		})
	}
}

func TestOwnedByAnotherLabIgnoresNodesInOwnNamespace(t *testing.T) {
	t.Parallel()

	link := &netlink.Veth{
		LinkAttrs: netlink.LinkAttrs{
			Name:     "eth1",
			AltNames: []string{ownershipAltNameFor("n2", "eth1")},
		},
	}

	if ownedByAnotherLab(link, newFakeNode("n1"), "eth1") {
		t.Fatal("did not expect a node in its own namespace to report another lab's interface")
	}
}

// Two labs with a node of the same name share a host bridge: each lab discovers and removes
// only its own ports.
func TestSharedBridgeOwnershipKeepsOtherLabsPorts(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("requires root to create network namespaces")
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	origin, err := netns.Get()
	if err != nil {
		t.Fatal(err)
	}
	defer origin.Close()
	defer func() { _ = netns.Set(origin) }()

	shared, err := netns.New()
	if err != nil {
		t.Fatal(err)
	}
	defer shared.Close()

	lab1 := newSharedNamespaceFakeNode("br-shared", "lab1")
	lab2 := newSharedNamespaceFakeNode("br-shared", "lab2")

	if err := netlink.LinkAdd(
		&netlink.Bridge{LinkAttrs: netlink.LinkAttrs{Name: "br-shared"}},
	); err != nil {
		t.Fatal(err)
	}
	br, err := netlink.LinkByName("br-shared")
	if err != nil {
		t.Fatal(err)
	}

	ports := map[string]string{
		"p1": ownershipAltName(sharedBridgeEndpoint(lab1, "p1")),
		"p2": ownershipAltName(sharedBridgeEndpoint(lab2, "p2")),
		"p3": ownershipAltNameFor("br-shared", "p3"),
		"p4": ownershipAltNameFor("br-shared", "p4"),
		"p5": "",
	}
	for name, altName := range ports {
		if err := netlink.LinkAdd(
			&netlink.Dummy{LinkAttrs: netlink.LinkAttrs{Name: name, MasterIndex: br.Attrs().Index}},
		); err != nil {
			t.Fatal(err)
		}
		if altName == "" {
			continue
		}
		link, err := netlink.LinkByName(name)
		if err != nil {
			t.Fatal(err)
		}
		if err := netlink.LinkAddAltName(link, altName); err != nil {
			t.Fatal(err)
		}
	}

	ctx := context.Background()
	owned, err := DiscoverOwnedInterfacesFor(
		ctx,
		lab1,
		"br-shared",
		nil,
		map[string]struct{}{"p3": {}},
	)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, iface := range owned {
		names = append(names, iface.Name)
		if iface.MasterName != "br-shared" {
			t.Fatalf("interface %q: got master %q, want br-shared", iface.Name, iface.MasterName)
		}
	}
	if want := []string{"p1", "p3"}; !slices.Equal(names, want) {
		t.Fatalf("discovered %v, want %v", names, want)
	}

	for _, tt := range []struct {
		iface       string
		allowLegacy bool
		wantErr     string
	}{
		{iface: "p1"},
		{iface: "p2", wantErr: "owned by another lab"},
		{iface: "p3", allowLegacy: true},
		{iface: "p4", wantErr: "owned by another lab"},
		{iface: "p5", wantErr: "not containerlab-owned"},
		{iface: "missing"},
	} {
		err := ValidateOwnedInterfaceFor(ctx, lab1, "br-shared", tt.iface, tt.allowLegacy)
		if tt.wantErr == "" {
			if err != nil {
				t.Fatalf("validate %s: unexpected error: %v", tt.iface, err)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
			t.Fatalf("validate %s: got error %v, want %q", tt.iface, err, tt.wantErr)
		}
	}

	for _, iface := range []string{"p1", "p2"} {
		if err := sharedBridgeEndpoint(lab1, iface).Remove(ctx); err != nil {
			t.Fatalf("remove %s: %v", iface, err)
		}
	}
	if _, err := netlink.LinkByName("p1"); err == nil {
		t.Fatal("expected the port of this lab to be removed")
	}
	if _, err := netlink.LinkByName("p2"); err != nil {
		t.Fatalf("expected the port of the other lab to stay: %v", err)
	}
}
