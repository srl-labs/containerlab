package links

import (
	"context"
	"errors"
	"fmt"
	"sort"

	"github.com/charmbracelet/log"
	"github.com/containernetworking/plugins/pkg/ns"
	clabutils "github.com/srl-labs/containerlab/utils"
	"github.com/vishvananda/netlink"
)

var ErrInterfaceUnowned = errors.New("interface is not marked as containerlab-owned")

// OwnedInterface describes a containerlab-owned interface discovered in a node's
// network namespace.
type OwnedInterface struct {
	Name        string
	Index       int
	PeerIndex   int
	MasterIndex int
	MasterName  string
	Type        string
	// Vxlan holds the tunnel parameters of a vxlan interface.
	Vxlan *VxlanParams
}

// DiscoverOwnedInterfaces returns containerlab-owned interfaces and the
// netlink metadata needed to verify veth link pairing.
func DiscoverOwnedInterfaces(
	ctx context.Context,
	node Node,
	endpointNames map[string]struct{},
) ([]OwnedInterface, error) {
	return DiscoverOwnedInterfacesFor(ctx, node, ownershipName(node), endpointNames, nil)
}

// DiscoverOwnedInterfacesFor discovers interfaces in node's namespace that
// carry ownership markers for ownerName. Parking nodes use this when the
// namespace and logical node differ. Interfaces in legacyIfaceNames may carry
// the marker that releases before lab-scoped markers gave interfaces of nodes
// in a shared namespace.
func DiscoverOwnedInterfacesFor(
	ctx context.Context,
	node Node,
	ownerName string,
	endpointNames map[string]struct{},
	legacyIfaceNames map[string]struct{},
) ([]OwnedInterface, error) {
	var interfaces []OwnedInterface

	err := node.ExecFunction(ctx, func(_ ns.NetNS) error {
		links, err := netlink.LinkList()
		if err != nil {
			return err
		}

		for _, link := range links {
			if link.Attrs().Name == "lo" || link.Attrs().Name == "eth0" {
				continue
			}
			name, owned := ownedEndpointName(link, node, ownerName, endpointNames, legacyIfaceNames)
			if !owned {
				continue
			}

			info := OwnedInterface{
				Name:        name,
				Index:       link.Attrs().Index,
				MasterIndex: link.Attrs().MasterIndex,
				Type:        link.Type(),
			}
			if info.MasterIndex != 0 {
				master, masterErr := netlink.LinkByIndex(info.MasterIndex)
				if masterErr != nil {
					return fmt.Errorf(
						"failed to discover master for %q: %w",
						name,
						masterErr,
					)
				}
				info.MasterName = master.Attrs().Name
			}
			if vxlan, ok := link.(*netlink.Vxlan); ok {
				info.Vxlan = vxlanParamsOf(vxlan)
			}
			if info.Type == "veth" {
				veth, ok := link.(*netlink.Veth)
				if !ok {
					veth = &netlink.Veth{LinkAttrs: *link.Attrs()}
				}
				peerIndex, peerErr := netlink.VethPeerIndex(veth)
				if peerErr != nil {
					return fmt.Errorf("failed to discover veth peer for %q: %w", name, peerErr)
				}
				info.PeerIndex = peerIndex
			}

			interfaces = append(interfaces, info)
		}

		return nil
	})
	if err != nil {
		return nil, err
	}

	sort.Slice(interfaces, func(i, j int) bool {
		return interfaces[i].Name < interfaces[j].Name
	})

	return interfaces, nil
}

func DiscoverOwnedInterfaceNames(
	ctx context.Context,
	node Node,
	endpointNames map[string]struct{},
) ([]string, error) {
	interfaces, err := DiscoverOwnedInterfaces(ctx, node, endpointNames)
	if err != nil {
		return nil, err
	}

	ifaceNames := make([]string, 0, len(interfaces))
	for _, iface := range interfaces {
		ifaceNames = append(ifaceNames, iface.Name)
	}
	sort.Strings(ifaceNames)

	return ifaceNames, nil
}

// ValidateOwnedInterface returns an error when an existing interface is not
// owned by the requested logical endpoint. Missing interfaces are valid.
func ValidateOwnedInterface(ctx context.Context, node Node, ifaceName string) error {
	return ValidateOwnedInterfaceFor(ctx, node, ownershipName(node), ifaceName, false)
}

// ValidateOwnedInterfaceFor validates an interface in node's namespace against
// a possibly different logical owner. Parking nodes use this when the
// interface remains owned by the original node. allowLegacy accepts the
// marker of releases before lab-scoped markers on nodes in a shared namespace.
func ValidateOwnedInterfaceFor(
	ctx context.Context,
	node Node,
	ownerName string,
	ifaceName string,
	allowLegacy bool,
) error {
	return node.ExecFunction(ctx, func(_ ns.NetNS) error {
		link, err := netlink.LinkByName(ifaceName)
		if _, notfound := err.(netlink.LinkNotFoundError); notfound {
			return nil
		}
		if err != nil {
			return err
		}
		if isOwnedBy(link, node, ownerName, ifaceName, allowLegacy) {
			return nil
		}
		if hasOwnershipAltName(link) && ownershipKey(node, ownerName) != ownerName {
			return fmt.Errorf(
				"interface %q on node %q is owned by another lab",
				ifaceName,
				node.GetShortName(),
			)
		}
		return fmt.Errorf(
			"interface %q on node %q exists but is not containerlab-owned",
			ifaceName,
			node.GetShortName(),
		)
	})
}

func RemoveOwnedInterface(ctx context.Context, node Node, ifaceName string) error {
	if node == nil || ifaceName == "" {
		return nil
	}

	return node.ExecFunction(ctx, func(_ ns.NetNS) error {
		link, err := netlink.LinkByName(clabutils.SanitizeInterfaceName(ifaceName))
		if _, notfound := err.(netlink.LinkNotFoundError); notfound {
			return removeBridgePort(ctx, node, ifaceName)
		}
		if err != nil {
			return err
		}
		if !isOwnedBy(link, node, ownershipName(node), ifaceName, true) {
			return fmt.Errorf(
				"%w: interface %q on node %q",
				ErrInterfaceUnowned,
				ifaceName,
				node.GetShortName(),
			)
		}

		if err = netlink.LinkDel(link); err != nil {
			return err
		}

		return removeBridgePort(ctx, node, ifaceName)
	})
}

// bridgePortDeleter removes a bridge port that can outlive its netdev. OVS ports created for an
// interface name Linux will not accept are named after the random netdev, so deleting the veth
// from the container side leaves the port behind.
type bridgePortDeleter interface {
	DeleteBridgePort(string) error
}

func removeBridgePort(ctx context.Context, node Node, ifaceName string) error {
	if node == nil || ifaceName == "" {
		return nil
	}

	cleaner, ok := node.(bridgePortDeleter)
	if !ok {
		return nil
	}

	// Best-effort, matching ovs.Delete. A missing bridge or a down ovsdb must not abort
	// destroy or reconcile and leave the container running.
	if err := cleaner.DeleteBridgePort(ifaceName); err != nil {
		log.FromContext(ctx).Errorf(
			"Could not remove bridge port %q on node %q: %v",
			ifaceName,
			node.GetShortName(),
			err,
		)
	}

	return nil
}

// ownedByAnotherLab reports whether link, an interface of a node in a shared
// namespace, carries an ownership marker other than the one this lab's node
// gives it.
func ownedByAnotherLab(link netlink.Link, node Node, ifaceName string) bool {
	ownerName := ownershipName(node)
	return ownershipKey(node, ownerName) != ownerName &&
		hasOwnershipAltName(link) &&
		!isOwnedBy(link, node, ownerName, ifaceName, true)
}

// ownedEndpointName returns the name of the endpoint of ownerName that link is
// deployed for: its kernel name, or else the one of endpointNames whose
// ownership marker it carries. Endpoints in legacyIfaceNames may carry the
// marker without the lab name that earlier releases gave them.
func ownedEndpointName(
	link netlink.Link,
	node Node,
	ownerName string,
	endpointNames map[string]struct{},
	legacyIfaceNames map[string]struct{},
) (string, bool) {
	isLegacy := func(name string) bool {
		_, legacy := legacyIfaceNames[name]
		return legacy
	}

	if name := link.Attrs().Name; isOwnedBy(link, node, ownerName, name, isLegacy(name)) {
		return name, true
	}
	if !hasOwnershipAltName(link) {
		return "", false
	}

	for name := range endpointNames {
		if isOwnedBy(link, node, ownerName, name, isLegacy(name)) {
			return name, true
		}
	}

	return "", false
}

// isOwnedBy reports whether link carries the ownership marker of the logical
// endpoint ownerName:ifaceName. Interfaces of mgmt-net links deployed by earlier
// releases carry a marker for the bridge name of the mgmt-net link node instead
// of the stable mgmt-net owner name, and are accepted as well. With allowLegacy,
// interfaces of nodes in a shared namespace may carry the marker without the
// lab name that earlier releases gave them.
func isOwnedBy(link netlink.Link, node Node, ownerName, ifaceName string, allowLegacy bool) bool {
	key := ownershipKey(node, ownerName)
	if HasOwnershipAltNameFor(link, key, ifaceName) {
		return true
	}

	if allowLegacy && key != ownerName && HasOwnershipAltNameFor(link, ownerName, ifaceName) {
		return true
	}

	if _, ok := node.(*mgmtBridgeLinkNode); ok && ownerName == mgmtNetOwnerName {
		return HasOwnershipAltNameFor(link, node.GetShortName(), ifaceName)
	}

	return false
}
