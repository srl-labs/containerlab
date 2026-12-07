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

var (
	releaseHostBridge = clabnodesbridge.ReleaseHostBridge
	releaseOVSBridge  = clabnodesovs.ReleaseBridge
	labUsesBridge     = clabnodesbridge.LabUsesBridge
)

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

// topologyEndpointNames returns the interface names that the links of topo give the node
// nodeName.
func topologyEndpointNames(topo *clabtypes.Topology, nodeName string) map[string]struct{} {
	names := map[string]struct{}{}
	if topo == nil {
		return names
	}

	for _, linkDef := range topo.Links {
		for _, ep := range linkDef.RawEndpoints() {
			if ep != nil && ep.Node == nodeName && ep.Iface != "" {
				names[ep.Iface] = struct{}{}
			}
		}
	}

	return names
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

	state, err := c.LoadState()
	if err != nil {
		log.FromContext(ctx).
			Warn("Unable to load the bridges recorded in the lab state", "error", err)
	}

	// the ports the lab deployed are those of the deployed topology in the lab state; a lab
	// without one may have deployed the ports of its topology, which holds for a bridge only
	// when the bridge records the lab as a user. Otherwise the lab may never have been
	// deployed, and its topology names ports of another lab.
	stateDeployed := state != nil && state.Topology != nil
	deployed := c.Config.Topology
	if stateDeployed {
		deployed = state.Topology
	}

	// the bridge nodes of each host bridge, which share the bridge of the node name before the
	// separator, with the ports the lab deployed for them
	names := map[string]map[string][]string{}
	addBridgeNode := func(nodeName string) {
		name := clabnodesbridge.BridgeName(nodeName)
		if names[name] == nil {
			names[name] = map[string][]string{}
		}
		names[name][nodeName] = sortedStringSet(topologyEndpointNames(deployed, nodeName))
	}
	ovsPorts := map[string][]string{}
	addOVSNode := func(nodeName string) {
		ovsPorts[nodeName] = sortedStringSet(topologyEndpointNames(deployed, nodeName))
	}
	for _, node := range c.Nodes {
		cfg := node.Config()
		switch {
		case cfg == nil:
		case cfg.Kind == clabnodesbridge.KindName && cfg.IsRootNamespaceBased:
			addBridgeNode(cfg.ShortName)
		case cfg.Kind == clabnodesovs.KindName:
			addOVSNode(cfg.ShortName)
		}
	}

	if state != nil && state.Topology != nil {
		for nodeName := range state.Topology.Nodes {
			if isHostBridge(state.Topology, nodeName) {
				addBridgeNode(nodeName)
			}
			if isOVSBridgeNode(state.Topology, nodeName) {
				addOVSNode(nodeName)
			}
		}
	}

	for _, name := range slices.Sorted(maps.Keys(names)) {
		if !stateDeployed && !c.labUsesBridge(ctx, name) {
			for nodeName := range names[name] {
				names[name][nodeName] = nil
			}
		}
		if err := releaseHostBridge(ctx, name, c.Config.Name, names[name]); err != nil {
			log.FromContext(ctx).Error("Failed to release bridge", "name", name, "error", err)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(ovsPorts)) {
		if err := releaseOVSBridge(ctx, name, c.Config.Name, ovsPorts[name]); err != nil {
			log.FromContext(ctx).Error("Failed to release OVS bridge", "name", name, "error", err)
		}
	}
}

// labUsesBridge reports whether the host bridge name records the lab as a user, which is
// assumed not to hold when the bridge cannot be read.
func (c *CLab) labUsesBridge(ctx context.Context, name string) bool {
	uses, err := labUsesBridge(name, c.Config.Name)
	if err != nil {
		log.FromContext(ctx).
			Warn("Unable to read the users of the bridge", "name", name, "error", err)
	}

	return uses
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

// hasDesiredHostBridge reports whether a node of the topology is a host bridge node of the
// bridge name.
func (c *CLab) hasDesiredHostBridge(name string) bool {
	for _, node := range c.Nodes {
		cfg := node.Config()
		if cfg != nil && cfg.Kind == clabnodesbridge.KindName && cfg.IsRootNamespaceBased &&
			clabnodesbridge.BridgeName(cfg.ShortName) == name {
			return true
		}
	}

	return false
}

// releaseRemovedBridges releases the bridges of the bridge nodes that left the topology, once
// the ports of these nodes are deleted. A failure is logged and does not stop apply: the bridge
// is left behind, as it is when destroy fails to release it.
func (c *CLab) releaseRemovedBridges(ctx context.Context, plan *applyPlan) {
	for _, nodeName := range slices.Sorted(maps.Keys(plan.removedBridges)) {
		if err := c.releaseRemovedBridge(ctx, plan, nodeName); err != nil {
			log.FromContext(ctx).
				Error("Failed to release bridge", "name", nodeName, "error", err)
		}
	}
}

// releaseRemovedBridge releases the bridge of the bridge node nodeName that left the topology.
func (c *CLab) releaseRemovedBridge(ctx context.Context, plan *applyPlan, nodeName string) error {
	if isOVSBridgeNode(plan.state.Topology, nodeName) {
		return releaseOVSBridge(
			ctx, nodeName, c.Config.Name,
			sortedStringSet(topologyEndpointNames(plan.state.Topology, nodeName)),
		)
	}

	holderName := networkModeContainerTarget(plan.removedBridges[nodeName])
	if holderName == "" {
		// a desired node of the same bridge keeps it and the lab as its user
		if c.hasDesiredHostBridge(clabnodesbridge.BridgeName(nodeName)) {
			return nil
		}

		return releaseHostBridge(
			ctx, clabnodesbridge.BridgeName(nodeName), c.Config.Name,
			map[string][]string{
				nodeName: sortedStringSet(topologyEndpointNames(plan.state.Topology, nodeName)),
			},
		)
	}

	// a deleted or recreated holder takes the bridge away with its namespace
	holder, desired := c.Nodes[holderName]
	if _, recreated := plan.recreatedNodeSet[holderName]; !desired || recreated ||
		!clabruntime.ContainerHasJoinableNetns(holder.GetContainerStatus(ctx)) {
		return nil
	}

	return clabnodesbridge.DeleteNamespacedBridge(ctx, holder, nodeName)
}
