package core

import (
	"context"
	"maps"
	"slices"
	"strings"

	"github.com/charmbracelet/log"
	clabnodesbridge "github.com/srl-labs/containerlab/nodes/bridge"
	clabnodesovs "github.com/srl-labs/containerlab/nodes/ovs"
	clabruntime "github.com/srl-labs/containerlab/runtime"
	clabtypes "github.com/srl-labs/containerlab/types"
)

var releaseHostBridge = clabnodesbridge.ReleaseHostBridge

// bridgeDevice is implemented by bridge nodes, which create their bridge when they are deployed.
type bridgeDevice interface {
	BridgeExists(ctx context.Context) (bool, error)
}

func isBridgeNode(topo *clabtypes.Topology, nodeName string) bool {
	return strings.ToLower(topo.GetNodeKind(nodeName)) == clabnodesbridge.KindName
}

// isHostBridge reports whether nodeName of topo is a bridge in the host namespace.
func isHostBridge(topo *clabtypes.Topology, nodeName string) bool {
	mode := topo.GetNodeNetworkMode(nodeName)
	return isBridgeNode(topo, nodeName) && (mode == "" || mode == "host")
}

// isOVSBridgeNode reports whether nodeName of topo is an Open vSwitch bridge.
func isOVSBridgeNode(topo *clabtypes.Topology, nodeName string) bool {
	return strings.ToLower(topo.GetNodeKind(nodeName)) == clabnodesovs.KindName
}

// labHasContainers reports whether the lab still has containers, which is assumed when they
// cannot be listed.
func (c *CLab) labHasContainers(ctx context.Context) bool {
	containers, err := c.ListContainers(ctx, WithListLabName(c.Config.Name))
	if err != nil {
		log.FromContext(ctx).
			Warn("Unable to list the containers of the lab, keeping its bridges", "error", err)
		return true
	}

	return len(containers) > 0
}

// releaseHostBridges releases the host bridges and the Open vSwitch bridges of the lab once its
// nodes are deleted: those of the topology, and those of the deployed topology in the lab state,
// which may have left the topology since. A destroy limited to some nodes keeps them, unless
// it leaves the lab without containers.
func (c *CLab) releaseHostBridges(ctx context.Context) {
	if len(c.nodeFilter) > 0 && c.labHasContainers(ctx) {
		return
	}

	// the bridge nodes of each host bridge, which share the bridge of the node name before the
	// separator
	names := map[string]map[string]struct{}{}
	addBridgeNode := func(nodeName string) {
		name := clabnodesbridge.BridgeName(nodeName)
		if names[name] == nil {
			names[name] = map[string]struct{}{}
		}
		names[name][nodeName] = struct{}{}
	}
	ovsNames := map[string]struct{}{}
	for _, node := range c.Nodes {
		cfg := node.Config()
		switch {
		case cfg == nil:
		case cfg.Kind == clabnodesbridge.KindName && cfg.IsRootNamespaceBased:
			addBridgeNode(cfg.ShortName)
		case cfg.Kind == clabnodesovs.KindName:
			ovsNames[cfg.ShortName] = struct{}{}
		}
	}

	state, err := c.LoadState()
	if err != nil {
		log.FromContext(ctx).
			Warn("Unable to load the bridges recorded in the lab state", "error", err)
	}
	if state != nil && state.Topology != nil {
		for nodeName := range state.Topology.Nodes {
			if isHostBridge(state.Topology, nodeName) {
				addBridgeNode(nodeName)
			}
			if isOVSBridgeNode(state.Topology, nodeName) {
				ovsNames[nodeName] = struct{}{}
			}
		}
	}

	for _, name := range slices.Sorted(maps.Keys(names)) {
		nodeNames := slices.Sorted(maps.Keys(names[name]))
		if err := releaseHostBridge(ctx, name, c.Config.Name, nodeNames); err != nil {
			log.FromContext(ctx).Error("Failed to release bridge", "name", name, "error", err)
		}
	}
	for _, name := range sortedStringSet(ovsNames) {
		if err := clabnodesovs.ReleaseBridge(ctx, name, c.Config.Name); err != nil {
			log.FromContext(ctx).Error("Failed to release OVS bridge", "name", name, "error", err)
		}
	}
}

// bridgeMissing reports whether nodeName is a bridge node whose bridge does not exist, e.g.
// because it was deleted outside of containerlab, so that apply creates it again.
func (c *CLab) bridgeMissing(ctx context.Context, nodeName string) (bool, error) {
	br, ok := c.Nodes[nodeName].(bridgeDevice)
	if !ok {
		return false, nil
	}

	exists, err := br.BridgeExists(ctx)

	return !exists, err
}

// planRemovedBridges records the bridge nodes of the deployed topology that the topology no
// longer has, with their network mode.
func (c *CLab) planRemovedBridges(plan *applyPlan) {
	if plan.state == nil || plan.state.Topology == nil {
		return
	}

	for nodeName := range plan.state.Topology.Nodes {
		_, desired := c.Nodes[nodeName]
		if desired || (!isBridgeNode(plan.state.Topology, nodeName) &&
			!isOVSBridgeNode(plan.state.Topology, nodeName)) {
			continue
		}
		plan.removedBridges[nodeName] = plan.state.Topology.GetNodeNetworkMode(nodeName)
	}
}

// releaseRemovedBridges releases the bridges of the bridge nodes that left the topology, once
// the ports of these nodes are deleted.
func (c *CLab) releaseRemovedBridges(ctx context.Context, plan *applyPlan) error {
	for _, nodeName := range slices.Sorted(maps.Keys(plan.removedBridges)) {
		if isOVSBridgeNode(plan.state.Topology, nodeName) {
			if err := clabnodesovs.ReleaseBridge(ctx, nodeName, c.Config.Name); err != nil {
				return err
			}
			continue
		}

		holderName := networkModeContainerTarget(plan.removedBridges[nodeName])
		if holderName == "" {
			err := releaseHostBridge(
				ctx, clabnodesbridge.BridgeName(nodeName), c.Config.Name, []string{nodeName},
			)
			if err != nil {
				return err
			}
			continue
		}

		// a deleted or recreated holder takes the bridge away with its namespace
		holder, desired := c.Nodes[holderName]
		if _, recreated := plan.recreatedNodeSet[holderName]; !desired || recreated ||
			!clabruntime.ContainerHasJoinableNetns(holder.GetContainerStatus(ctx)) {
			continue
		}
		if err := clabnodesbridge.DeleteNamespacedBridge(ctx, holder, nodeName); err != nil {
			return err
		}
	}

	return nil
}
