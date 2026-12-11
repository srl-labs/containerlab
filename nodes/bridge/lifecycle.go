// Copyright 2026 Nokia
// Licensed under the BSD 3-Clause License.
// SPDX-License-Identifier: BSD-3-Clause

package bridge

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/charmbracelet/log"
	"github.com/containernetworking/plugins/pkg/ns"
	clablinks "github.com/srl-labs/containerlab/links"
	clabnodes "github.com/srl-labs/containerlab/nodes"
	"github.com/vishvananda/netlink"
	"golang.org/x/sys/unix"
)

const (
	// createdAlias is the alias of the bridges containerlab creates. A host bridge without it was
	// created outside of containerlab and is never deleted.
	createdAlias = "containerlab:bridge"
	// userAltNamePrefix starts the altname that each lab using a host bridge containerlab created
	// puts on the bridge, so that the bridge stays until the last of these labs releases it.
	userAltNamePrefix = "clab-u-"
)

var (
	// bridgesLockPath serializes host bridge creation and deletion across containerlab processes.
	bridgesLockPath = "/run/lock/clab-bridges.lock"
	bridgesMu       sync.Mutex

	// bridgesLockTimeout bounds the wait for the lock held by another containerlab process.
	bridgesLockTimeout       = 2 * time.Minute
	bridgesLockRetryInterval = 100 * time.Millisecond

	deleteBridgeFwdRules = deleteIPTablesBridgeFwdRule
)

// BridgeName returns the name of the bridge device of the bridge node nodeName.
func BridgeName(nodeName string) string {
	name, _, _ := strings.Cut(nodeName, bridgeNodeSep)
	return name
}

// WithBridgesLock runs fn while holding the lock that serializes host bridge creation and deletion
// across containerlab processes, including the ovs-bridge kind.
func WithBridgesLock(fn func() error) error {
	bridgesMu.Lock()
	defer bridgesMu.Unlock()

	if err := os.MkdirAll(filepath.Dir(bridgesLockPath), 0o755); err != nil {
		return fmt.Errorf("creating bridge lock directory: %w", err)
	}

	// The file is only flocked, never written, so it is opened read-only. 0o644 lets a
	// non-root caller co-acquire the lock with a prior root caller.
	f, err := os.OpenFile(bridgesLockPath, os.O_CREATE|os.O_RDONLY, 0o644)
	if err != nil {
		return fmt.Errorf("opening bridge lock %q: %w", bridgesLockPath, err)
	}
	defer func() {
		if cerr := f.Close(); cerr != nil {
			log.Warn("closing bridge lock", "error", cerr, "path", bridgesLockPath)
		}
	}()

	if err := flockWithTimeout(f); err != nil {
		return err
	}

	return fn()
}

// flockWithTimeout takes the exclusive lock on f, logging when another containerlab process
// holds it and giving up after bridgesLockTimeout.
func flockWithTimeout(f *os.File) error {
	deadline := time.Now().Add(bridgesLockTimeout)
	logged := false

	for {
		err := unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB)
		if err == nil {
			return nil
		}
		if !errors.Is(err, unix.EWOULDBLOCK) {
			return fmt.Errorf("acquiring bridge lock: %w", err)
		}

		if !logged {
			log.Info("Waiting for the bridge lock held by another containerlab process",
				"path", bridgesLockPath)
			logged = true
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("timed out after %s waiting for the bridge lock %q",
				bridgesLockTimeout, bridgesLockPath)
		}
		time.Sleep(bridgesLockRetryInterval)
	}
}

func userAltName(lab, bridgeName string) string {
	sum := sha1.Sum([]byte(lab + "\x00" + bridgeName))
	return userAltNamePrefix + hex.EncodeToString(sum[:8])
}

// createBridge creates the bridge name in the current namespace, marks it as created by
// containerlab and brings it up.
func createBridge(name string) (netlink.Link, error) {
	br := &netlink.Bridge{LinkAttrs: netlink.LinkAttrs{Name: name}}
	if err := netlink.LinkAdd(br); err != nil {
		return nil, fmt.Errorf("failed to create bridge %q: %w", name, err)
	}

	link, err := netlink.LinkByName(name)
	if err != nil {
		return nil, fmt.Errorf("failed to set up bridge %q: %w", name, err)
	}

	err = netlink.LinkSetAlias(link, createdAlias)
	if err == nil {
		err = netlink.LinkSetUp(link)
	}
	if err != nil {
		_ = netlink.LinkDel(link)
		return nil, fmt.Errorf("failed to set up bridge %q: %w", name, err)
	}

	// read the bridge again to see its alias
	return netlink.LinkByName(name)
}

// lookupBridge returns the bridge name in the current namespace, or nil when it does not exist.
func lookupBridge(name string) (netlink.Link, error) {
	link, err := netlink.LinkByName(name)
	if _, notfound := err.(netlink.LinkNotFoundError); notfound {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if link.Type() != "bridge" {
		return nil, fmt.Errorf("interface %q exists and is not a bridge", name)
	}

	return link, nil
}

// LabUsesBridge reports whether lab is recorded as a user of the host bridge name, which holds
// for the bridges containerlab created for it.
func LabUsesBridge(name, lab string) (bool, error) {
	link, err := lookupBridge(name)
	if err != nil || link == nil {
		return false, err
	}

	return slices.Contains(link.Attrs().AltNames, userAltName(lab, name)), nil
}

// ensureHostBridge creates the host bridge name when it does not exist, brings it up when it
// is down and records lab as a user of the host bridges containerlab created. Bridges created
// outside of containerlab are otherwise left as they are.
func ensureHostBridge(ctx context.Context, name, lab string) error {
	return WithBridgesLock(func() error {
		link, err := lookupBridge(name)
		if err != nil {
			return err
		}

		if link == nil {
			if link, err = createBridge(name); err != nil {
				return err
			}
			log.FromContext(ctx).Info("Created bridge", "name", name)
		} else if link.Attrs().Flags&net.FlagUp == 0 {
			// a bridge created outside of containerlab may be down; a port attached to a bridge
			// that is down does not pass traffic
			if err := netlink.LinkSetUp(link); err != nil {
				return fmt.Errorf("failed to bring up bridge %q: %w", name, err)
			}
			log.FromContext(ctx).Info("Bringing up existing bridge", "name", name)
		}

		if link.Attrs().Alias != createdAlias {
			return nil
		}

		altName := userAltName(lab, name)
		if slices.Contains(link.Attrs().AltNames, altName) {
			return nil
		}

		err = netlink.LinkAddAltName(link, altName)
		if errors.Is(err, syscall.EOPNOTSUPP) {
			log.FromContext(ctx).Warn(
				"kernel does not support interface altnames; a bridge containerlab created is "+
					"deleted once no interfaces are attached, even if other labs still use it",
				"bridge", name,
			)
			return nil
		}

		return err
	})
}

// ReleaseHostBridge removes lab from the users of the host bridge name. The ports that lab
// deployed for its bridge nodes on this bridge are deleted first: they outlive the nodes when the
// other end of their link is not in a container namespace. nodePorts maps these bridge nodes to
// the port names lab recorded for them, see deleteLabPorts. A bridge containerlab created is
// deleted together with its forwarding rules once no other lab uses it and no interface is
// attached to it.
func ReleaseHostBridge(
	ctx context.Context,
	name, lab string,
	nodePorts map[string][]string,
) error {
	return WithBridgesLock(func() error {
		link, err := lookupBridge(name)
		if err != nil || link == nil {
			return err
		}

		if err := deleteLabPorts(ctx, link, lab, nodePorts); err != nil {
			return err
		}

		if link.Attrs().Alias != createdAlias {
			return nil
		}

		altName := userAltName(lab, name)
		if slices.Contains(link.Attrs().AltNames, altName) {
			if err := netlink.LinkDelAltName(link, altName); err != nil {
				return fmt.Errorf("failed to remove lab %q from bridge %q: %w", lab, name, err)
			}
		}

		if slices.ContainsFunc(link.Attrs().AltNames, func(alt string) bool {
			return alt != altName && strings.HasPrefix(alt, userAltNamePrefix)
		}) {
			log.FromContext(ctx).Info("Keeping bridge, other labs use it", "name", name)
			return nil
		}

		deleted, err := deleteUnusedBridge(ctx, link)
		if err != nil || !deleted {
			return err
		}

		// a rule left behind keeps forwarding for a bridge of the same name created later
		if err := deleteBridgeFwdRules(ctx, name); err != nil {
			log.FromContext(ctx).Warn(
				"failed to delete the forwarding rules of bridge", "name", name, "error", err,
			)
		}

		return nil
	})
}

// deleteLabPorts deletes the ports of the bridge br that carry the ownership marker lab gave them
// as ports of its bridge nodes, the keys of nodePorts. Deleting one end of a veth pair deletes the
// other end, which is how the netdev left by an Open vSwitch port goes away. Ports without such a
// marker, and those of other labs, are kept.
//
// Ports that earlier releases created carry a marker without the lab name, which every lab with a
// bridge node of the same name shares. Such a port is deleted only when its name is among the
// ports nodePorts records for the node, so the ports another lab deployed on the bridge with an
// earlier release are kept.
func deleteLabPorts(
	ctx context.Context,
	br netlink.Link,
	lab string,
	nodePorts map[string][]string,
) error {
	links, err := netlink.LinkList()
	if err != nil {
		return err
	}

	for _, l := range links {
		name := l.Attrs().Name
		if l.Attrs().MasterIndex != br.Attrs().Index || !ownedByLab(l, lab, nodePorts) {
			continue
		}

		// the other end of a link between two bridges may already be deleted with this one
		if err := netlink.LinkDel(l); err != nil && !errors.Is(err, syscall.ENODEV) {
			return fmt.Errorf("failed to delete port %q of bridge %q: %w",
				name, br.Attrs().Name, err)
		}
		log.FromContext(ctx).Info("Deleted port of bridge", "name", name, "bridge", br.Attrs().Name)
	}

	return nil
}

// ownedByLab reports whether port carries the ownership marker lab gave it as a port of one of
// the bridge nodes in nodePorts.
func ownedByLab(port netlink.Link, lab string, nodePorts map[string][]string) bool {
	// the marker hashes the topology interface name, which differs from the kernel name when
	// the topology name is not a valid interface name
	name := port.Attrs().Name
	for node, recorded := range nodePorts {
		if clablinks.HasLabOwnershipAltNameFor(
			port,
			lab,
			node,
			name,
			slices.Contains(recorded, name),
		) {
			return true
		}
		for _, topoName := range recorded {
			if clablinks.HasLabOwnershipAltNameFor(port, lab, node, topoName, true) {
				return true
			}
		}
	}

	return false
}

// ensureNamespacedBridge creates the bridge name in the namespace of the container hosting it
// when it does not exist, and brings it up.
func ensureNamespacedBridge(ctx context.Context, holder clabnodes.Node, name string) error {
	return holder.ExecFunction(ctx, func(_ ns.NetNS) error {
		link, err := lookupBridge(name)
		if err != nil {
			return err
		}
		if link == nil {
			_, err = createBridge(name)
			return err
		}

		return netlink.LinkSetUp(link)
	})
}

// DeleteNamespacedBridge deletes the bridge of the bridge node nodeName from the namespace of
// the container holder when no interface is attached to it.
func DeleteNamespacedBridge(ctx context.Context, holder clabnodes.Node, nodeName string) error {
	return holder.ExecFunction(ctx, func(_ ns.NetNS) error {
		link, err := lookupBridge(BridgeName(nodeName))
		if err != nil || link == nil {
			return err
		}

		_, err = deleteUnusedBridge(ctx, link)
		return err
	})
}

// deleteUnusedBridge deletes the bridge br from the current namespace unless interfaces are
// attached to it.
func deleteUnusedBridge(ctx context.Context, br netlink.Link) (bool, error) {
	links, err := netlink.LinkList()
	if err != nil {
		return false, err
	}

	var ports []string
	for _, l := range links {
		if l.Attrs().MasterIndex == br.Attrs().Index {
			ports = append(ports, l.Attrs().Name)
		}
	}
	if len(ports) > 0 {
		log.FromContext(ctx).Info(
			"Keeping bridge, interfaces are attached to it",
			"name", br.Attrs().Name,
			"interfaces", strings.Join(ports, ","),
		)
		return false, nil
	}

	if err := netlink.LinkDel(br); err != nil {
		return false, fmt.Errorf("failed to delete bridge %q: %w", br.Attrs().Name, err)
	}
	log.FromContext(ctx).Info("Deleted bridge", "name", br.Attrs().Name)

	return true, nil
}
