package core

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"sort"
	"strings"

	"github.com/charmbracelet/log"
	clabconstants "github.com/srl-labs/containerlab/constants"
	clablinks "github.com/srl-labs/containerlab/links"
	clabnodes "github.com/srl-labs/containerlab/nodes"
	clabnodesbridge "github.com/srl-labs/containerlab/nodes/bridge"
	clabnodestailscale "github.com/srl-labs/containerlab/nodes/tailscale"
	clabruntime "github.com/srl-labs/containerlab/runtime"
	clabtypes "github.com/srl-labs/containerlab/types"
	clabutils "github.com/srl-labs/containerlab/utils"
)

type applyEndpointKey struct {
	node  string
	iface string
}

func (k applyEndpointKey) String() string {
	return k.node + ":" + k.iface
}

type applyEndpointRef struct {
	key        applyEndpointKey
	node       clablinks.Node
	bestEffort bool
}

type applyPlan struct {
	bridgePorts        map[string]map[string]struct{}
	currentNodes       map[string]*runtimeNodeGroup
	addedNodeSet       map[string]struct{}
	deletedNodeSet     map[string]struct{}
	recreatedNodeSet   map[string]struct{}
	restartNodeSet     map[string]struct{}
	linkRestartNodeSet map[string]struct{}
	nodeDiffs          map[string]*clabtypes.TopologyDiff
	addedLinks         []clablinks.Link
	plannedLinkSet     map[int]struct{}
	staleEndpoints     []applyEndpointRef
	desiredEndpointSet map[applyEndpointKey]struct{}
	// stateEndpointSet holds the endpoints of the previously deployed topology.
	stateEndpointSet map[applyEndpointKey]struct{}
	liveEndpointSet  map[applyEndpointKey]struct{}
	liveEndpointInfo map[applyEndpointKey]clablinks.OwnedInterface
	endpointNodes    map[string]clablinks.Node
	state            *LabState
	parkedNodeSet    map[string]struct{}
	startNodeSet     map[string]struct{}
	// removedBridges maps the bridge nodes that left the topology to their network mode.
	removedBridges map[string]string
	// nodeChangeReasons explains per node why apply restarts or recreates it,
	// e.g. "added link" or "config drift: image".
	nodeChangeReasons map[string]string
}

func (p *applyPlan) empty() bool {
	return len(p.addedNodeSet) == 0 &&
		len(p.deletedNodeSet) == 0 &&
		len(p.recreatedNodeSet) == 0 &&
		len(p.startNodeSet) == 0 &&
		len(p.restartNodeSet) == 0 &&
		len(p.linkRestartNodeSet) == 0 &&
		len(p.addedLinks) == 0 &&
		len(p.staleEndpoints) == 0 &&
		len(p.removedBridges) == 0
}

func newApplyPlan(currentNodes map[string]*runtimeNodeGroup, state *LabState) *applyPlan {
	stateEndpointSet := map[applyEndpointKey]struct{}{}
	if state != nil {
		for _, ep := range state.Endpoints {
			stateEndpointSet[applyEndpointKey{node: ep.Node, iface: ep.Interface}] = struct{}{}
		}
	}

	return &applyPlan{
		currentNodes:       currentNodes,
		addedNodeSet:       map[string]struct{}{},
		deletedNodeSet:     map[string]struct{}{},
		recreatedNodeSet:   map[string]struct{}{},
		parkedNodeSet:      map[string]struct{}{},
		startNodeSet:       map[string]struct{}{},
		restartNodeSet:     map[string]struct{}{},
		linkRestartNodeSet: map[string]struct{}{},
		nodeDiffs:          map[string]*clabtypes.TopologyDiff{},
		plannedLinkSet:     map[int]struct{}{},
		desiredEndpointSet: map[applyEndpointKey]struct{}{},
		stateEndpointSet:   stateEndpointSet,
		liveEndpointSet:    map[applyEndpointKey]struct{}{},
		liveEndpointInfo:   map[applyEndpointKey]clablinks.OwnedInterface{},
		endpointNodes:      map[string]clablinks.Node{},
		state:              state,
		nodeChangeReasons:  map[string]string{},
		removedBridges:     map[string]string{},
	}
}

func (p *applyPlan) isExternallyManaged(nodeName string) bool {
	if p == nil {
		return false
	}
	node := p.currentNodes[nodeName]
	return node != nil && node.external
}

func (p *applyPlan) isRootNamespaceNode(nodeName string) bool {
	if p == nil {
		return false
	}
	node := p.currentNodes[nodeName]
	return node != nil && node.rootNamespaceBased
}

func (p *applyPlan) isNamespacedNode(nodeName string) bool {
	if p == nil {
		return false
	}
	node := p.currentNodes[nodeName]
	return node != nil && node.namespaced
}

func (p *applyPlan) isNonContainerNode(nodeName string) bool {
	return p.isExternallyManaged(nodeName) || p.isRootNamespaceNode(nodeName) ||
		p.isNamespacedNode(nodeName)
}

// isNewNonContainerNode reports whether a non-container node (bridge, host,
// ext-container) is absent from the previously deployed topology. Such nodes
// exist outside the lab, so they are always listed as current nodes, even
// when the topology has just added them.
func (p *applyPlan) isNewNonContainerNode(nodeName string) bool {
	if !p.isNonContainerNode(nodeName) || p.state == nil || p.state.Topology == nil {
		return false
	}
	_, exists := p.state.Topology.Nodes[nodeName]
	return !exists
}

// networkModeContainerTarget returns the referenced node name for a
// "network-mode: container:<name>" config, or "" if networkMode does not
// share another container's network namespace.
func networkModeContainerTarget(networkMode string) string {
	if target, shared := strings.CutPrefix(networkMode, "container:"); shared {
		return target
	}
	return ""
}

// checkApplyNetworkModeTargets rejects apply when a node's network-mode:
// container:<target> target is being removed from the topology while the
// dependent node stays desired. Deleting the target would leave the
// dependent silently attached to a defunct network namespace.
func (c *CLab) checkApplyNetworkModeTargets(plan *applyPlan) error {
	if plan == nil {
		return nil
	}

	for _, nodeName := range sortedNodeNames(c.Nodes) {
		networkMode := c.Nodes[nodeName].Config().NetworkMode
		target := networkModeContainerTarget(networkMode)
		if target == "" {
			continue
		}
		if _, deleted := plan.deletedNodeSet[target]; deleted {
			return fmt.Errorf(
				"node %q has network-mode %q, but %q is being removed from the topology; "+
					"remove or retarget %q as well",
				nodeName,
				networkMode,
				target,
				nodeName,
			)
		}
	}

	return nil
}

// planNetworkModeCascade forces recreation of nodes whose network-mode:
// container:<target> target is itself being recreated. Docker binds
// NetworkMode to the target container's ID at creation time, so a plain
// restart of the dependent cannot rebind it to the target's new container;
// only recreating the dependent does. A reverse dependency graph visits each
// node and dependency at most once, including long namespace-sharing chains.
func (c *CLab) planNetworkModeCascade(plan *applyPlan) {
	if plan == nil || len(plan.recreatedNodeSet) == 0 {
		return
	}

	dependents := make(map[string][]string)
	for name, node := range c.Nodes {
		if target := networkModeContainerTarget(node.Config().NetworkMode); target != "" {
			dependents[target] = append(dependents[target], name)
		}
	}
	queue := make([]string, 0, len(c.Nodes))
	for name := range plan.recreatedNodeSet {
		queue = append(queue, name)
	}
	for i := 0; i < len(queue); i++ {
		target := queue[i]
		for _, nodeName := range dependents[target] {
			if _, recreated := plan.recreatedNodeSet[nodeName]; recreated {
				continue
			}
			if _, added := plan.addedNodeSet[nodeName]; added {
				continue
			}

			plan.recreatedNodeSet[nodeName] = struct{}{}
			delete(plan.restartNodeSet, nodeName)
			delete(plan.linkRestartNodeSet, nodeName)
			plan.nodeChangeReasons[nodeName] = fmt.Sprintf(
				"network-mode target %q recreated", target,
			)
			queue = append(queue, nodeName)
		}
	}
}

func (c *CLab) planApply(
	ctx context.Context,
	currentNodes map[string]*runtimeNodeGroup,
) (*applyPlan, error) {
	state, err := c.LoadState()
	if err != nil {
		log.FromContext(ctx).Warn("Failed to load state file", "error", err)
	}

	plan := newApplyPlan(currentNodes, state)

	for _, nodeName := range sortedNodeNames(c.Nodes) {
		if _, exists := currentNodes[nodeName]; !exists {
			status := c.Nodes[nodeName].GetContainerStatus(ctx)
			if status != clabruntime.NotFound {
				return nil, fmt.Errorf(
					"node %q container %q already exists outside the runtime lab state",
					nodeName,
					c.Nodes[nodeName].Config().LongName,
				)
			}

			plan.addedNodeSet[nodeName] = struct{}{}
			continue
		}

		if plan.isNewNonContainerNode(nodeName) {
			plan.addedNodeSet[nodeName] = struct{}{}
			continue
		}

		missing, err := c.bridgeMissing(ctx, nodeName)
		if err != nil {
			return nil, err
		}
		if missing {
			plan.addedNodeSet[nodeName] = struct{}{}
		}
	}

	for _, nodeName := range sortedRuntimeNodeGroupNames(currentNodes) {
		if _, exists := c.Nodes[nodeName]; !exists {
			plan.deletedNodeSet[nodeName] = struct{}{}
		}
	}
	c.planRemovedBridges(plan)

	if err := c.checkApplyNetworkModeTargets(plan); err != nil {
		return nil, err
	}

	if err := c.planNodeReconciliation(ctx, plan); err != nil {
		return nil, err
	}

	c.planParkedNodes(ctx, plan)
	c.planStoppedNodes(ctx, plan)

	plan.desiredEndpointSet = c.linkEndpointSet()

	if err := c.discoverLiveApplyEndpoints(ctx, plan); err != nil {
		return nil, err
	}

	if err := c.validateDesiredEndpointOwnership(ctx, plan); err != nil {
		return nil, err
	}

	c.planDeletedEndpoints(ctx, plan)

	for _, linkIdx := range sortedLinkIndexes(c.Links) {
		link := c.Links[linkIdx]
		if !plan.linkNeedsDeploy(link) {
			continue
		}

		plan.addDeployApplyLink(linkIdx, link)

		for _, ep := range clablinks.RuntimeEndpoints(link) {
			nodeName := ep.GetNode().GetShortName()
			if _, exists := currentNodes[nodeName]; !exists {
				continue
			}
			if _, added := plan.addedNodeSet[nodeName]; added {
				continue
			}

			c.planAffectedApplyNode(ctx, plan, nodeName, "added link")
		}
	}

	// Link reconciliation can request additional recreations. Propagate namespace
	// dependencies only after those decisions, then park every affected live node.
	c.planNetworkModeCascade(plan)
	c.planTailscaleSidecarRecreates(plan)
	c.planParkedNodes(ctx, plan)
	c.planRecreatedNodeLinks(plan)
	for nodeName := range plan.recreatedNodeSet {
		delete(plan.restartNodeSet, nodeName)
		delete(plan.linkRestartNodeSet, nodeName)
		delete(plan.startNodeSet, nodeName)
	}
	if err := c.planNetworkModeRestarts(plan); err != nil {
		return nil, err
	}

	return plan, nil
}

func (p *applyPlan) addDeployApplyLink(linkIdx int, link clablinks.Link) {
	if _, planned := p.plannedLinkSet[linkIdx]; planned {
		return
	}

	p.plannedLinkSet[linkIdx] = struct{}{}
	p.addedLinks = append(p.addedLinks, link)
}

func (c *CLab) planParkedNodes(ctx context.Context, plan *applyPlan) {
	if plan == nil {
		return
	}

	for nodeName := range plan.recreatedNodeSet {
		if _, parked := plan.parkedNodeSet[nodeName]; parked {
			continue
		}
		node, exists := c.Nodes[nodeName]
		if !exists {
			continue
		}
		if clabruntime.ContainerHasJoinableNetns(node.GetContainerStatus(ctx)) {
			plan.parkedNodeSet[nodeName] = struct{}{}
		}
	}
}

func (c *CLab) planStoppedNodes(ctx context.Context, plan *applyPlan) {
	if plan == nil {
		return
	}

	for nodeName := range plan.currentNodes {
		if plan.isNonContainerNode(nodeName) {
			continue
		}
		node, exists := c.Nodes[nodeName]
		if !exists {
			continue
		}
		if _, deleted := plan.deletedNodeSet[nodeName]; deleted {
			continue
		}
		if _, added := plan.addedNodeSet[nodeName]; added {
			continue
		}
		if _, recreated := plan.recreatedNodeSet[nodeName]; recreated {
			continue
		}

		switch node.GetContainerStatus(ctx) {
		case clabruntime.Stopped, clabruntime.Created:
			plan.startNodeSet[nodeName] = struct{}{}
		}
	}
}

func (c *CLab) planRecreatedNodeLinks(plan *applyPlan) {
	if plan == nil || len(plan.recreatedNodeSet) == 0 {
		return
	}

	rebuildSet := make(map[string]struct{}, len(plan.recreatedNodeSet))
	for nodeName := range plan.recreatedNodeSet {
		if _, parked := plan.parkedNodeSet[nodeName]; parked {
			continue
		}
		rebuildSet[nodeName] = struct{}{}
	}

	for _, linkIdx := range sortedLinkIndexes(c.Links) {
		link := c.Links[linkIdx]
		if !linkTouchesNodeSet(link, rebuildSet) {
			continue
		}

		plan.addDeployApplyLink(linkIdx, link)
	}
}

func linkTouchesNodeSet(link clablinks.Link, nodeSet map[string]struct{}) bool {
	if len(nodeSet) == 0 {
		return false
	}

	for _, ep := range clablinks.RuntimeEndpoints(link) {
		key := endpointKeyFromEndpoint(ep)
		if _, exists := nodeSet[key.node]; exists {
			return true
		}
	}

	return false
}

func (c *CLab) planDeletedEndpoints(ctx context.Context, plan *applyPlan) {
	plannedEndpointSet := map[applyEndpointKey]struct{}{}

	for _, key := range sortedEndpointKeys(plan.liveEndpointSet) {
		if _, exists := plan.desiredEndpointSet[key]; exists {
			continue
		}
		c.addStaleApplyEndpoint(ctx, plan, plannedEndpointSet, key)
	}
}

func (c *CLab) addStaleApplyEndpoint(
	ctx context.Context,
	plan *applyPlan,
	plannedEndpointSet map[applyEndpointKey]struct{},
	key applyEndpointKey,
) {
	if key.node == "" || key.iface == "" {
		return
	}
	if _, exists := plannedEndpointSet[key]; exists {
		return
	}
	if _, desired := plan.desiredEndpointSet[key]; desired {
		return
	}

	node, exists := plan.endpointNode(key.node)
	if !exists {
		node, exists = c.applyLinkNode(key.node)
	}
	if !exists {
		return
	}

	plannedEndpointSet[key] = struct{}{}
	plan.staleEndpoints = append(plan.staleEndpoints, applyEndpointRef{key: key, node: node})

	if _, exists := c.Nodes[key.node]; exists {
		if _, added := plan.addedNodeSet[key.node]; !added {
			c.planAffectedApplyNode(ctx, plan, key.node, "deleted endpoint")
		}
	}

	c.addDerivedHostStaleEndpoints(plan, plannedEndpointSet, key)
}

// addDerivedHostStaleEndpoints plans the removal of the host interfaces a
// vxlan-stitch link of the stale endpoint key would have. The names are a guess
// covering interfaces the state file does not record: those of labs deployed by
// releases without recorded endpoints, and those left by a failed apply.
func (c *CLab) addDerivedHostStaleEndpoints(
	plan *applyPlan,
	plannedEndpointSet map[applyEndpointKey]struct{},
	key applyEndpointKey,
) {
	if key.node == "host" {
		return
	}
	if _, exists := c.Nodes[key.node]; !exists {
		return
	}

	hostNode, exists := c.applyLinkNode("host")
	if !exists {
		return
	}

	for _, iface := range []string{
		fmt.Sprintf("ve-%s_%s", key.node, key.iface),
		fmt.Sprintf("vx-%s_%s", key.node, key.iface),
	} {
		hostKey := applyEndpointKey{node: "host", iface: iface}
		if _, planned := plannedEndpointSet[hostKey]; planned {
			continue
		}
		if _, desired := plan.desiredEndpointSet[hostKey]; desired {
			continue
		}
		// Recorded endpoints are planned from the live interfaces instead.
		if _, recorded := plan.stateEndpointSet[hostKey]; recorded {
			continue
		}

		plannedEndpointSet[hostKey] = struct{}{}
		plan.staleEndpoints = append(
			plan.staleEndpoints,
			applyEndpointRef{key: hostKey, node: hostNode, bestEffort: true},
		)
	}
}

func (c *CLab) discoverLiveApplyEndpoints(
	ctx context.Context,
	plan *applyPlan,
) error {
	knownEndpointSet := plan.knownEndpointSet()
	desiredNodes := c.applyEndpointDiscoveryNodes(plan)
	for _, nodeName := range sortedLinkNodeNames(desiredNodes) {
		n := desiredNodes[nodeName]
		if _, exists := plan.currentNodes[nodeName]; !exists && !isApplySpecialNode(nodeName) {
			continue
		}

		if _, recreate := plan.recreatedNodeSet[nodeName]; recreate {
			if _, parked := plan.parkedNodeSet[nodeName]; !parked {
				continue
			}
		}
		if _, added := plan.addedNodeSet[nodeName]; added {
			if _, parked := plan.parkedNodeSet[nodeName]; !parked {
				continue
			}
		}
		if _, start := plan.startNodeSet[nodeName]; start {
			parkingNode, ok := c.applyParkingLinkNode(nodeName)
			if !ok {
				continue
			}
			n = parkingNode
		} else if !isApplySpecialNode(nodeName) && !plan.isRootNamespaceNode(nodeName) {
			status := c.Nodes[nodeName].GetContainerStatus(ctx)
			if !clabruntime.ContainerHasJoinableNetns(status) {
				if plan.isExternallyManaged(nodeName) {
					return fmt.Errorf(
						"externally managed node %q is %s; "+
							"start it outside containerlab before running apply",
						nodeName,
						status,
					)
				}
				return fmt.Errorf(
					"node %q is %s; apply requires existing nodes to have a joinable network namespace",
					nodeName,
					status,
				)
			}
		}

		plan.setEndpointNode(nodeName, n)

		interfaces, err := clablinks.DiscoverOwnedInterfacesFor(
			ctx,
			n,
			nodeName,
			endpointNames(knownEndpointSet, nodeName),
			plan.legacyEndpointNames(nodeName),
		)
		if err != nil {
			return fmt.Errorf(
				"failed to discover runtime interfaces for node %q: %w",
				nodeName,
				err,
			)
		}

		for _, iface := range interfaces {
			key := applyEndpointKey{node: nodeName, iface: iface.Name}
			// The host and management namespaces also hold the interfaces of other labs.
			if _, known := knownEndpointSet[key]; !known && isApplySpecialNode(nodeName) {
				continue
			}
			plan.liveEndpointSet[key] = struct{}{}
			plan.liveEndpointInfo[key] = iface
		}
	}

	return nil
}

func (c *CLab) validateDesiredEndpointOwnership(
	ctx context.Context,
	plan *applyPlan,
) error {
	legacyNames := map[string]map[string]struct{}{}
	for _, key := range sortedEndpointKeys(plan.desiredEndpointSet) {
		if _, added := plan.addedNodeSet[key.node]; added {
			continue
		}

		node, exists := plan.endpointNode(key.node)
		if !exists {
			node, exists = c.applyLinkNode(key.node)
		}
		if !exists {
			continue
		}

		names, cached := legacyNames[key.node]
		if !cached {
			names = plan.legacyEndpointNames(key.node)
			legacyNames[key.node] = names
		}
		_, allowLegacy := names[key.iface]

		if err := clablinks.ValidateOwnedInterfaceFor(
			ctx,
			node,
			key.node,
			key.iface,
			allowLegacy,
		); err != nil {
			return fmt.Errorf(
				"desired endpoint %s cannot be reconciled: %w",
				key.String(),
				err,
			)
		}
	}

	return nil
}

func (c *CLab) applyParkingLinkNode(nodeName string) (clablinks.Node, bool) {
	node, exists := c.Nodes[nodeName]
	if !exists || node.Config() == nil || node.Config().LongName == "" {
		return nil, false
	}

	parkPath, err := clabutils.GetNamedNetNS(
		clabutils.ParkingNetnsName(node.Config().LongName),
	)
	if err != nil {
		return nil, false
	}

	return clablinks.NewParkingNode(node.Config().LongName, parkPath), true
}

// knownEndpointSet returns the endpoints of the current and the previously deployed topology.
func (p *applyPlan) knownEndpointSet() map[applyEndpointKey]struct{} {
	known := map[applyEndpointKey]struct{}{}
	maps.Copy(known, p.desiredEndpointSet)
	maps.Copy(known, p.stateEndpointSet)

	return known
}

// endpointNames returns the interface names of the endpoints of nodeName in endpointSet.
func endpointNames(endpointSet map[applyEndpointKey]struct{}, nodeName string) map[string]struct{} {
	names := map[string]struct{}{}
	for key := range endpointSet {
		if key.node == nodeName {
			names[key.iface] = struct{}{}
		}
	}

	return names
}

// legacyEndpointNames returns the interfaces of a host namespace node that may carry the
// ownership marker without the lab name that earlier releases created. Only interfaces this
// lab deployed qualify, so the marker of another lab's interface on a node of the same name,
// such as a shared bridge, is not taken for this lab's. Without a deployed baseline the
// desired interfaces qualify.
func (p *applyPlan) legacyEndpointNames(nodeName string) map[string]struct{} {
	if !p.isRootNamespaceNode(nodeName) {
		return nil
	}

	if p.state != nil && p.state.Topology != nil {
		return topologyEndpointNames(p.state.Topology, nodeName)
	}

	return endpointNames(p.desiredEndpointSet, nodeName)
}

// linkEndpointSet returns the runtime endpoints of the topology links.
func (c *CLab) linkEndpointSet() map[applyEndpointKey]struct{} {
	endpointSet := map[applyEndpointKey]struct{}{}
	for _, link := range c.Links {
		for _, ep := range clablinks.RuntimeEndpoints(link) {
			endpointSet[endpointKeyFromEndpoint(ep)] = struct{}{}
		}
	}

	return endpointSet
}

func (c *CLab) applyEndpointDiscoveryNodes(plan *applyPlan) map[string]clablinks.Node {
	nodes := make(map[string]clablinks.Node, len(c.Nodes)+2)
	for nodeName, node := range c.Nodes {
		nodes[nodeName] = node
	}

	for _, key := range sortedEndpointKeys(plan.knownEndpointSet()) {
		if _, exists := nodes[key.node]; exists {
			continue
		}
		if node, exists := c.applyLinkNode(key.node); exists {
			nodes[key.node] = node
		}
	}

	return nodes
}

func (c *CLab) applyLinkNode(nodeName string) (clablinks.Node, bool) {
	if node, exists := c.Nodes[nodeName]; exists {
		return node, true
	}
	node, exists := c.getSpecialLinkNodes()[nodeName]
	return node, exists
}

func isApplySpecialNode(nodeName string) bool {
	return nodeName == "host" || nodeName == "mgmt-net"
}

func (c *CLab) planAffectedApplyNode(
	ctx context.Context,
	plan *applyPlan,
	nodeName string,
	change string,
) {
	if nodeName == "" {
		return
	}
	if _, planned := plan.linkRestartNodeSet[nodeName]; planned {
		return
	}
	if _, planned := plan.recreatedNodeSet[nodeName]; planned {
		return
	}

	node, exists := c.Nodes[nodeName]
	if !exists {
		return
	}
	if plan.isExternallyManaged(nodeName) {
		log.FromContext(ctx).Info(
			"Applying link change without node lifecycle action",
			"node", nodeName,
			"change", change,
			"externally-managed", true,
		)
		return
	}

	overridden := clabnodes.LinkApplyModeOverrideForNode(ctx, node) != ""

	switch clabnodes.LinkApplyModeForNode(ctx, node) {
	case clabnodes.LinkApplyModeLive:
		log.FromContext(ctx).Info(
			"Applying link change without node lifecycle action",
			"node",
			nodeName,
			"change",
			change,
		)
	case clabnodes.LinkApplyModeRestart:
		plan.linkRestartNodeSet[nodeName] = struct{}{}
		plan.nodeChangeReasons[nodeName] = change
		log.FromContext(ctx).Info(
			"Node will be restarted to apply link change",
			"node",
			nodeName,
			"change",
			change,
		)
	case clabnodes.LinkApplyModeRecreate:
		plan.recreatedNodeSet[nodeName] = struct{}{}
		delete(plan.restartNodeSet, nodeName)
		delete(plan.linkRestartNodeSet, nodeName)
		plan.nodeChangeReasons[nodeName] = change

		if overridden {
			log.FromContext(ctx).Info("Node will be recreated to apply link change",
				"node", nodeName, "change", change, "link-apply-mode", "recreate")
		} else {
			log.FromContext(ctx).Info(
				"Node will be recreated to apply link change since its kind does not declare "+
					"live link support; if the NOS detects hot-plugged interfaces, set "+
					"link-apply-mode: live on the node to avoid the recreation",
				"node", nodeName,
				"change", change,
			)
		}
	}
}

func (c *CLab) resolveNodeConfigFromTopology(
	topo *clabtypes.Topology,
	nodeName string,
) *clabtypes.NodeConfig {
	if topo == nil {
		return nil
	}
	if topo.GetNodeKind(nodeName) == clabnodestailscale.KindName &&
		topo.GetNodeLabels(nodeName)[clabconstants.InternalNode] == "true" {
		topo = &clabtypes.Topology{Nodes: map[string]*clabtypes.NodeDefinition{
			nodeName: topo.Nodes[nodeName],
		}}
	}

	binds, _ := topo.GetNodeBinds(nodeName)
	portSet, _, _ := topo.GetNodePorts(nodeName)
	kind := topo.GetNodeKind(nodeName)
	privileged := topo.GetNodePrivileged(
		nodeName,
		c.privilegedByDefault(strings.ToLower(kind)),
	)

	nodeCfg := &clabtypes.NodeConfig{
		ShortName:    nodeName,
		Hostname:     topo.GetNodeHostname(nodeName),
		Kind:         kind,
		NodeType:     topo.GetNodeType(nodeName),
		Image:        topo.GetNodeImage(nodeName),
		Entrypoint:   topo.GetNodeEntrypoint(nodeName),
		Cmd:          topo.GetNodeCmd(nodeName),
		Exec:         topo.GetNodeExec(nodeName),
		Env:          topo.GetNodeEnv(nodeName),
		Binds:        binds,
		Devices:      topo.GetNodeDevices(nodeName),
		CapAdd:       topo.GetNodeCapAdd(nodeName),
		Privileged:   privileged,
		CgroupnsMode: topo.GetNodeCgroupnsMode(nodeName),
		CgroupParent: topo.GetNodeCgroupParent(nodeName),
		PidMode:      topo.GetNodePidMode(nodeName),
		Tmpfs:        topo.GetNodeTmpfs(nodeName),
		SecurityOpts: topo.GetNodeSecurityOpts(nodeName),
		ShmSize:      topo.GetNodeShmSize(nodeName),
		PortSet:      portSet,
		User:         topo.GetNodeUser(nodeName),
		NetworkMode:  topo.GetNodeNetworkMode(nodeName),
		MgmtNet:      topo.GetNodeMgmtNet(nodeName),
		Runtime:      topo.GetNodeRuntime(nodeName),
		CPU:          topo.GetNodeCPU(nodeName),
		CPUSet:       topo.GetNodeCPUSet(nodeName),
		Memory:       topo.GetNodeMemory(nodeName),
		License:      topo.GetNodeLicense(nodeName),
	}

	kindSpecificConfig, err := c.decodeKindSpecificConfig(topo, nodeName, strings.ToLower(kind))
	if err != nil {
		// A state file can hold keys a later release rejects; such a node counts as changed.
		kindSpecificConfig = clabnodes.InvalidKindSpecificConfig{Err: err.Error()}
	}

	nodeCfg.KindSpecificConfig = kindSpecificConfig

	return nodeCfg
}

func (c *CLab) planNodeReconciliation(ctx context.Context, plan *applyPlan) error {
	if plan == nil || plan.currentNodes == nil {
		return nil
	}

	var oldTopo *clabtypes.Topology
	if plan.state != nil {
		oldTopo = plan.state.Topology
	}

	for nodeName := range plan.currentNodes {
		node, exists := c.Nodes[nodeName]
		if !exists {
			continue
		}
		if _, added := plan.addedNodeSet[nodeName]; added {
			continue
		}

		oldNodeConfig := c.resolveNodeConfigFromTopology(oldTopo, nodeName)
		newNodeConfig := c.resolveNodeConfigFromTopology(c.Config.Topology, nodeName)
		diff := node.ComputeDiff(oldNodeConfig, newNodeConfig)
		plan.nodeDiffs[nodeName] = diff

		result, err := node.GetReconcilePlan(ctx, diff)
		if err != nil {
			return fmt.Errorf("reconcile planning failed for node %q: %w", nodeName, err)
		}
		if plan.isNonContainerNode(nodeName) && result.Action != clabtypes.TopologyDiffActionNone {
			if !plan.isExternallyManaged(nodeName) {
				// a bridge has no container to restart or recreate, and its settings are
				// applied when it is deployed and when its ports are attached
				return fmt.Errorf(
					"node %q can't be changed in a deployed lab (%s); "+
						"deploy the lab with --reconfigure to apply the change",
					nodeName,
					configDriftReason(diff),
				)
			}
			return fmt.Errorf(
				"node %q is externally managed and cannot be %s for %s",
				nodeName,
				result.Action,
				configDriftReason(diff),
			)
		}

		switch result.Action {
		case clabtypes.TopologyDiffActionRestart:
			plan.restartNodeSet[nodeName] = struct{}{}
			plan.nodeChangeReasons[nodeName] = configDriftReason(diff)
		case clabtypes.TopologyDiffActionRecreate:
			plan.recreatedNodeSet[nodeName] = struct{}{}
			plan.nodeChangeReasons[nodeName] = configDriftReason(diff)
		}
	}

	return nil
}

func configDriftReason(diff *clabtypes.TopologyDiff) string {
	if diff == nil || len(diff.Fields) == 0 {
		return "config drift"
	}

	return "config drift: " + strings.Join(diff.Fields, ", ")
}

func (c *CLab) reconcileNodes(ctx context.Context, plan *applyPlan) error {
	if plan == nil || plan.currentNodes == nil {
		return nil
	}

	for nodeName := range plan.currentNodes {
		node, exists := c.Nodes[nodeName]
		if !exists {
			continue
		}
		if _, added := plan.addedNodeSet[nodeName]; added {
			continue
		}
		if plan.isRootNamespaceNode(nodeName) || plan.isNamespacedNode(nodeName) {
			continue
		}
		// Recreated nodes are handled exclusively by the apply pipeline
		// (park -> delete -> deploy -> restore). Calling Reconcile here would
		// delete the container before parkRecreatedNodes can capture its
		// interfaces, breaking the recreate flow.
		if _, recreated := plan.recreatedNodeSet[nodeName]; recreated {
			continue
		}

		diff := plan.nodeDiffs[nodeName]

		result, err := node.Reconcile(ctx, diff)
		if err != nil {
			return fmt.Errorf("reconcile failed for node %q: %w", nodeName, err)
		}

		if result.Action == clabtypes.TopologyDiffActionRestart {
			if err := c.waitNodeRunning(ctx, node); err != nil {
				return err
			}
			if err := c.waitNodeHealthyIfAvailable(ctx, node); err != nil {
				return err
			}
		}
	}

	return nil
}

func (p *applyPlan) linkNeedsDeploy(link clablinks.Link) bool {
	for _, ep := range clablinks.RuntimeEndpoints(link) {
		key := endpointKeyFromEndpoint(ep)
		if _, parked := p.parkedNodeSet[key.node]; !parked {
			if _, added := p.addedNodeSet[key.node]; added {
				return true
			}
		}
		if _, live := p.liveEndpointSet[key]; !live {
			return true
		}
	}

	return !p.linkIntact(link)
}

func (p *applyPlan) linkIntact(link clablinks.Link) bool {
	if len(p.liveEndpointInfo) == 0 {
		return true
	}
	if !p.vxlanTunnelIntact(link) {
		return false
	}

	endpoints := clablinks.RuntimeEndpoints(link)
	if len(endpoints) != 2 {
		return true
	}

	left, leftOK := p.liveEndpointInfo[endpointKeyFromEndpoint(endpoints[0])]
	right, rightOK := p.liveEndpointInfo[endpointKeyFromEndpoint(endpoints[1])]
	if !leftOK || !rightOK {
		return false
	}

	if p.bridgeMasterMismatch(endpoints[0], left) ||
		p.bridgeMasterMismatch(endpoints[1], right) {
		return false
	}

	return left.PeerIndex != 0 &&
		right.PeerIndex != 0 &&
		left.PeerIndex == right.Index &&
		right.PeerIndex == left.Index
}

// vxlanTunnelIntact reports whether the live vxlan interface of a vxlan or
// vxlan-stitch link has the tunnel parameters the link defines.
func (p *applyPlan) vxlanTunnelIntact(link clablinks.Link) bool {
	ep, want := clablinks.VxlanTunnel(link)
	if ep == nil {
		return true
	}

	live, ok := p.liveEndpointInfo[endpointKeyFromEndpoint(ep)]

	return ok && live.Vxlan != nil && live.Vxlan.Equal(want)
}

// bridgePortChecker is implemented by bridge nodes whose ports do not have the bridge device as
// their master, such as Open vSwitch bridges: the kernel attaches the ports of all of them to the
// datapath device.
type bridgePortChecker interface {
	HasBridgePort(ifaceName string) (bool, error)
}

// bridgeMasterMismatch reports whether the live interface of a bridge endpoint is
// attached to a bridge other than the one the endpoint resolves to, e.g. after a
// mgmt-net link moved to another management network. mgmt-net endpoints whose
// management network bridge is not resolved are not checked.
func bridgeMasterMismatch(ep clablinks.Endpoint, live clablinks.OwnedInterface) bool {
	return bridgeMasterMismatchCached(ep, live, nil)
}

// bridgePortLister is implemented by bridge nodes that list all their ports in one call, so a
// plan does not look up each port separately.
type bridgePortLister interface {
	BridgePorts() ([]string, error)
}

// bridgeMasterMismatch is the package function using the port sets cached in the plan.
func (p *applyPlan) bridgeMasterMismatch(
	ep clablinks.Endpoint,
	live clablinks.OwnedInterface,
) bool {
	if p.bridgePorts == nil {
		p.bridgePorts = map[string]map[string]struct{}{}
	}

	return bridgeMasterMismatchCached(ep, live, p.bridgePorts)
}

func bridgeMasterMismatchCached(
	ep clablinks.Endpoint,
	live clablinks.OwnedInterface,
	cache map[string]map[string]struct{},
) bool {
	node := ep.GetNode()
	switch node.GetLinkEndpointType() {
	case clablinks.LinkEndpointTypeBridgeNS:
		return live.MasterName != clabnodesbridge.BridgeName(node.GetShortName())
	case clablinks.LinkEndpointTypeBridge:
		if clablinks.IsUnresolvedMgmtBridgeEndpoint(ep) {
			return false
		}
		if lister, ok := node.(bridgePortLister); ok && cache != nil {
			name := node.GetShortName()
			set, cached := cache[name]
			if !cached {
				ports, err := lister.BridgePorts()
				if err != nil {
					// a port that can't be looked up is attached again
					return true
				}
				set = make(map[string]struct{}, len(ports))
				for _, port := range ports {
					set[port] = struct{}{}
				}
				cache[name] = set
			}
			_, attached := set[live.Name]
			return !attached
		}
		if checker, ok := node.(bridgePortChecker); ok {
			// a port that can't be looked up is attached again
			attached, err := checker.HasBridgePort(live.Name)
			return err != nil || !attached
		}
		return live.MasterName != node.GetShortName()
	}

	return false
}

func (p *applyPlan) deployNodeNames() []string {
	if p == nil {
		return nil
	}

	nodeNames := make([]string, 0, len(p.addedNodeSet)+len(p.recreatedNodeSet))

	for nodeName := range p.addedNodeSet {
		nodeNames = append(nodeNames, nodeName)
	}
	for nodeName := range p.recreatedNodeSet {
		if _, added := p.addedNodeSet[nodeName]; !added {
			nodeNames = append(nodeNames, nodeName)
		}
	}

	sort.Strings(nodeNames)
	return nodeNames
}

func (c *CLab) deleteApplyEndpoints(
	ctx context.Context,
	refs []applyEndpointRef,
) error {
	for _, ref := range refs {
		// Best-effort endpoints are guessed names that mostly do not exist.
		if !ref.bestEffort {
			log.FromContext(ctx).Info("Deleting link endpoint", "endpoint", ref.key.String())
		}
		if err := clablinks.RemoveOwnedInterface(ctx, ref.node, ref.key.iface); err != nil {
			if ref.bestEffort && errors.Is(err, clablinks.ErrInterfaceUnowned) {
				log.FromContext(ctx).Debugf("skipping best-effort endpoint delete: %v", err)
				continue
			}
			return err
		}
	}

	return nil
}

func (p *applyPlan) setEndpointNode(nodeName string, node clablinks.Node) {
	if nodeName == "" || node == nil {
		return
	}
	p.endpointNodes[nodeName] = node
}

func (p *applyPlan) endpointNode(nodeName string) (clablinks.Node, bool) {
	node, ok := p.endpointNodes[nodeName]
	return node, ok
}

func endpointKeyFromEndpoint(ep clablinks.Endpoint) applyEndpointKey {
	if ep == nil || ep.GetNode() == nil {
		return applyEndpointKey{}
	}
	nodeName := ep.GetNode().GetShortName()
	if ep.IsNodeless() && ep.GetNode().GetLinkEndpointType() == clablinks.LinkEndpointTypeBridge {
		nodeName = "mgmt-net"
	}
	return applyEndpointKey{
		node:  nodeName,
		iface: ep.GetIfaceName(),
	}
}

func applyLinkName(link clablinks.Link) string {
	endpoints := clablinks.RuntimeEndpoints(link)
	names := make([]string, 0, len(endpoints))
	for _, ep := range endpoints {
		key := endpointKeyFromEndpoint(ep)
		if key.node == "" || key.iface == "" {
			continue
		}
		names = append(names, key.String())
	}
	sort.Strings(names)

	return strings.Join(names, " -- ")
}

func applyLinkNames(links []clablinks.Link) []string {
	names := make([]string, 0, len(links))
	for _, link := range links {
		names = append(names, applyLinkName(link))
	}
	return names
}

func applyDeletedEndpointNames(refs []applyEndpointRef) []string {
	names := make([]string, 0, len(refs))
	for _, ref := range refs {
		if ref.bestEffort {
			continue
		}
		names = append(names, ref.key.String())
	}
	return names
}

func sortedNodeNames(nodes map[string]clabnodes.Node) []string {
	names := make([]string, 0, len(nodes))
	for name := range nodes {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func sortedLinkNodeNames(nodes map[string]clablinks.Node) []string {
	names := make([]string, 0, len(nodes))
	for name := range nodes {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func sortedLinkIndexes(links map[int]clablinks.Link) []int {
	indexes := make([]int, 0, len(links))
	for idx := range links {
		indexes = append(indexes, idx)
	}
	sort.Ints(indexes)
	return indexes
}

func sortedEndpointKeys(endpointSet map[applyEndpointKey]struct{}) []applyEndpointKey {
	keys := make([]applyEndpointKey, 0, len(endpointSet))
	for key := range endpointSet {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].node == keys[j].node {
			return keys[i].iface < keys[j].iface
		}
		return keys[i].node < keys[j].node
	})
	return keys
}

func sortedStringSet(values map[string]struct{}) []string {
	result := make([]string, 0, len(values))
	for value := range values {
		result = append(result, value)
	}
	sort.Strings(result)
	return result
}

func unionStringSets(sets ...map[string]struct{}) map[string]struct{} {
	result := map[string]struct{}{}
	for _, set := range sets {
		for value := range set {
			result[value] = struct{}{}
		}
	}
	return result
}
