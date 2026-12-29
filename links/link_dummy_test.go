package links

import (
	"context"
	"net"
	"os"
	"runtime"
	"testing"

	"github.com/containernetworking/plugins/pkg/ns"
	"github.com/vishvananda/netlink"
	"github.com/vishvananda/netns"
)

type localNamespaceFakeNode struct {
	*fakeNode
}

func (*localNamespaceFakeNode) AddLinkToContainer(
	_ context.Context,
	_ netlink.Link,
	f func(ns.NetNS) error,
) error {
	return f(nil)
}

func TestLinkDummyDeploySetsMulticast(t *testing.T) {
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

	target, err := netns.New()
	if err != nil {
		t.Fatal(err)
	}
	defer target.Close()

	l := NewLinkDummy()
	l.MTU = 9214
	node := &localNamespaceFakeNode{fakeNode: newFakeNode("node1")}
	ep := NewEndpointDummy(NewEndpointGeneric(node, "eth1", l))
	l.Endpoints = []Endpoint{ep}
	if err := l.Deploy(context.Background(), ep); err != nil {
		t.Fatal(err)
	}

	link, err := netlink.LinkByName(ep.GetIfaceName())
	if err != nil {
		t.Fatal(err)
	}
	want := net.FlagUp | net.FlagMulticast
	if got := link.Attrs().Flags; got&want != want {
		t.Fatalf("%s has flags %v, want %v", ep.GetIfaceName(), got, want)
	}
}
