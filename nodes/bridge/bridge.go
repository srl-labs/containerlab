// Copyright 2020 Nokia
// Licensed under the BSD 3-Clause License.
// SPDX-License-Identifier: BSD-3-Clause

package bridge

import (
	"context"
	"fmt"
	"strings"

	"github.com/charmbracelet/log"
	"github.com/containernetworking/plugins/pkg/ns"
	clabconstants "github.com/srl-labs/containerlab/constants"
	clabexec "github.com/srl-labs/containerlab/exec"
	clablinks "github.com/srl-labs/containerlab/links"
	clabnodes "github.com/srl-labs/containerlab/nodes"
	clabnodesstate "github.com/srl-labs/containerlab/nodes/state"
	clabruntime "github.com/srl-labs/containerlab/runtime"
	"github.com/srl-labs/containerlab/runtime/docker/firewall"
	"github.com/srl-labs/containerlab/runtime/docker/firewall/definitions"
	clabtypes "github.com/srl-labs/containerlab/types"
	clabutils "github.com/srl-labs/containerlab/utils"
	"github.com/vishvananda/netlink"
)

// KindName is the name of the bridge kind.
const KindName = "bridge"

var kindNames = []string{KindName}

// bridgeNodeSep is a separator used in the bridge name to distinguish
// bridges attached to different namespaces in the topology.
var bridgeNodeSep = "|"

const (
	generateable     = true
	generateIfFormat = "eth%d"
)

// Register registers the node in the NodeRegistry.
func Register(r *clabnodes.NodeRegistry) {
	generateNodeAttributes := clabnodes.NewGenerateNodeAttributes(generateable, generateIfFormat)
	nrea := clabnodes.NewNodeRegistryEntryAttributes(nil, generateNodeAttributes, nil).
		WithKindSpecificConfig(kindSpecificConfig)

	r.Register(kindNames, func() clabnodes.Node {
		return new(bridge)
	}, nrea)
}

// KindSpecificConfig is the bridge kind-specific config, set as keys on the node definition.
type KindSpecificConfig struct {
	// L2Transparency lets the bridge ports forward layer 2 control frames, such as STP, LACP,
	// LLDP and 802.1X. Defaults to true.
	L2Transparency bool `yaml:"l2-transparency" json:"l2-transparency"`
}

// SetDefaults implements clabnodes.KindSpecificConfigDefaulter.
func (c *KindSpecificConfig) SetDefaults() { c.L2Transparency = true }

var kindSpecificConfig clabnodes.KindSpecificConfigSpec[KindSpecificConfig]

// kindSpecificCfg returns the kind-specific config of the bridge.
func (b *bridge) kindSpecificCfg() *KindSpecificConfig { return kindSpecificConfig.Of(b.Cfg) }

type bridge struct {
	clabnodes.DefaultNode
	containerNs string
	nodesMap    map[string]clabnodes.Node
}

func (s *bridge) Init(cfg *clabtypes.NodeConfig, opts ...clabnodes.NodeOption) error {
	// Init DefaultNode
	s.DefaultNode = *clabnodes.NewDefaultNode(s)

	s.Cfg = cfg
	for _, o := range opts {
		o(s)
	}
	if s.Cfg.NetworkMode == "" || s.Cfg.NetworkMode == "host" {
		s.Cfg.IsRootNamespaceBased = true
	} else {
		var err error
		s.containerNs, err = clabutils.ContainerNameFromNetworkMode(s.Config().NetworkMode)
		if err != nil {
			return err
		}
	}
	return nil
}

// nameWithoutSeparatorSuffix returns the bridge name without the separator suffix
// used to distinguish bridges attached to different namespaces in the topology.
// For example, if the bridge name is "br0|ns1", it will return "br0".
func (n *bridge) nameWithoutSeparatorSuffix() string {
	s := n.GetShortName()
	if idx := strings.Index(s, bridgeNodeSep); idx != -1 {
		return s[:idx]
	}
	return s
}

func (n *bridge) Deploy(ctx context.Context, dp *clabnodes.DeployParams) error {
	// store nodes map for later use
	n.nodesMap = dp.Nodes

	var err error
	if n.containerNs != "" {
		holder, ok := dp.Nodes[n.containerNs]
		if !ok {
			return fmt.Errorf("unable to find node %s", n.containerNs)
		}
		err = ensureNamespacedBridge(ctx, holder, n.nameWithoutSeparatorSuffix())
	} else {
		err = ensureHostBridge(
			ctx,
			n.nameWithoutSeparatorSuffix(),
			n.Cfg.Labels[clabconstants.Containerlab],
		)
	}
	if err != nil {
		return err
	}

	n.SetState(clabnodesstate.Deployed)
	return nil
}

// SetTopologyNodes gives a bridge in the namespace of a container access to the container before
// the bridge is deployed, e.g. when apply inspects a running lab.
func (n *bridge) SetTopologyNodes(nodes map[string]clabnodes.Node) {
	n.nodesMap = nodes
}

// GetContainerStatus returns the status of the container whose namespace has the bridge. A host
// bridge has no container.
func (n *bridge) GetContainerStatus(ctx context.Context) clabruntime.ContainerStatus {
	if n.containerNs == "" {
		return n.DefaultNode.GetContainerStatus(ctx)
	}
	holder, ok := n.nodesMap[n.containerNs]
	if !ok {
		return clabruntime.NotFound
	}

	return holder.GetContainerStatus(ctx)
}

// LinkApplyMode is live: ports are attached to and detached from a running bridge.
func (*bridge) LinkApplyMode(context.Context) clabnodes.LinkApplyMode {
	return clabnodes.LinkApplyModeLive
}

// ParkEndpoints is a noop: the ports of a bridge in the namespace of a container are parked
// with the interfaces of the container when apply recreates it.
func (*bridge) ParkEndpoints(context.Context) error { return nil }

// RestoreEndpoints is a noop, the container restores the ports of the bridge with its
// interfaces. PostDeploy attaches them to the bridge again.
func (*bridge) RestoreEndpoints(context.Context) error { return nil }

// CreatesBridge reports that the node creates its bridge when it does not exist, so the bridge
// does not have to exist when the links are verified.
func (*bridge) CreatesBridge() bool { return true }

// BridgeExists reports whether the bridge device of the node exists. The bridge in the
// namespace of a container that is not running is gone with the namespace.
func (n *bridge) BridgeExists(ctx context.Context) (bool, error) {
	if n.containerNs != "" && !clabruntime.ContainerHasJoinableNetns(n.GetContainerStatus(ctx)) {
		return false, nil
	}

	exists := false
	err := n.ExecFunction(ctx, func(_ ns.NetNS) error {
		link, err := lookupBridge(n.nameWithoutSeparatorSuffix())
		exists = link != nil
		return err
	})

	return exists, err
}

func (*bridge) Delete(_ context.Context) error {
	// the host bridge and its forwarding rules are released once the nodes attached to it are
	// deleted, see ReleaseHostBridge
	return nil
}

func (*bridge) GetImages(_ context.Context) map[string]string { return map[string]string{} }

// DeleteNetnsSymlink is a noop for bridge nodes.
func (b *bridge) DeleteNetnsSymlink(context.Context) (err error) { return nil }

func (b *bridge) PostDeploy(ctx context.Context, _ *clabnodes.PostDeployParams) error {
	if b.containerNs != "" {
		return b.attachRestoredPorts(ctx)
	}
	return b.installIPTablesBridgeFwdRule(ctx)
}

// attachRestoredPorts attaches the ports of a bridge in the namespace of a container that are
// not attached to it, which is the case for the ports apply restores after recreating the
// container.
func (b *bridge) attachRestoredPorts(ctx context.Context) error {
	return b.ExecFunction(ctx, func(_ ns.NetNS) error {
		br, err := netlink.LinkByName(b.nameWithoutSeparatorSuffix())
		if err != nil {
			return err
		}

		for _, ep := range b.GetEndpoints() {
			port, err := netlink.LinkByName(clabutils.SanitizeInterfaceName(ep.GetIfaceName()))
			if _, notfound := err.(netlink.LinkNotFoundError); notfound {
				continue
			}
			if err != nil {
				return err
			}
			if port.Attrs().MasterIndex == br.Attrs().Index ||
				!clablinks.HasOwnershipAltNameFor(port, b.GetShortName(), ep.GetIfaceName()) {
				continue
			}

			if err := attachPort(ctx, port, br, b.kindSpecificCfg().L2Transparency); err != nil {
				return fmt.Errorf("failed to attach %q to bridge %q: %w",
					ep.GetIfaceName(), b.nameWithoutSeparatorSuffix(), err)
			}
			if err := netlink.LinkSetUp(port); err != nil {
				return err
			}
			log.FromContext(ctx).Info("Attached restored port to bridge",
				"node", b.GetShortName(), "port", ep.GetIfaceName())
		}

		return nil
	})
}

func (b *bridge) GetNSPath(ctx context.Context) (string, error) {
	if b.containerNs != "" {
		node, ok := b.nodesMap[b.containerNs]
		if !ok {
			return "", fmt.Errorf("unable to find node %s", b.containerNs)
		}
		return node.GetNSPath(ctx)
	}
	curns, err := ns.GetCurrentNS()
	if err != nil {
		return "", err
	}
	return curns.Path(), nil
}

func (b *bridge) CheckDeploymentConditions(ctx context.Context) error {
	err := b.VerifyHostRequirements(ctx)
	if err != nil {
		return err
	}

	if strings.HasPrefix(b.Cfg.NetworkMode, "container:") {
		_, suffix, found := strings.Cut(b.GetShortName(), bridgeNodeSep)
		if holder := b.Cfg.NetworkMode[len("container:"):]; !found || holder != suffix {
			return fmt.Errorf("container based bridge requires container name as suffix %s != %s",
				holder, suffix)
		}
	}

	// a missing host bridge is created on deploy, which an interface of another type or a name
	// the kernel does not accept prevents
	if b.containerNs == "" {
		name := b.nameWithoutSeparatorSuffix()
		err = b.ExecFunction(ctx, func(_ ns.NetNS) error {
			link, err := lookupBridge(name)
			if err != nil || link != nil {
				return err
			}
			if !clablinks.IsValidInterfaceName(name) {
				return fmt.Errorf("bridge %q does not exist and can't be created: an interface "+
					"name has at most 15 characters, without spaces and slashes", name)
			}
			return nil
		})
	}

	return err
}

func (*bridge) PullImage(_ context.Context) error { return nil }

// UpdateConfigWithRuntimeInfo is a noop for bridges.
func (*bridge) UpdateConfigWithRuntimeInfo(_ context.Context) error { return nil }

// GetContainers is a noop for bridges.
func (*bridge) GetContainers(_ context.Context) ([]clabruntime.GenericContainer, error) {
	return nil, nil
}

// RunExec is a noop for bridge kind.
func (b *bridge) RunExec(ctx context.Context, _ *clabexec.ExecCmd) (*clabexec.ExecResult, error) {
	log.FromContext(ctx).Warnf("Exec operation is not implemented for kind %q", b.Config().Kind)
	return nil, clabexec.ErrRunExecNotSupported
}

func (b *bridge) AddLinkToContainer(
	ctx context.Context,
	link netlink.Link,
	f func(ns.NetNS) error,
) error {
	if b.Cfg.NetworkMode != "" {
		return b.addLinkToContainerNamespace(ctx, link, f)
	}
	return b.addLinkToContainerHost(ctx, link, f)
}

func (b *bridge) addLinkToContainerNamespace(
	ctx context.Context,
	link netlink.Link,
	f func(ns.NetNS) error,
) error {
	cntName, err := clabutils.ContainerNameFromNetworkMode(b.Config().NetworkMode)
	if err != nil {
		return err
	}
	err = b.nodesMap[cntName].AddLinkToContainer(ctx, link, func(nn ns.NetNS) error {
		// get the bridge as netlink.Link
		br, err := netlink.LinkByName(b.nameWithoutSeparatorSuffix())
		if err != nil {
			return err
		}

		// The link's ifindex may have changed when it entered this namespace.
		movedLink, err := netlink.LinkByName(link.Attrs().Name)
		if err != nil {
			return fmt.Errorf(
				"failed to find link %q in bridge namespace: %w",
				link.Attrs().Name,
				err,
			)
		}

		// assign the bridge to the link as master
		err = attachPort(ctx, movedLink, br, b.kindSpecificCfg().L2Transparency)
		if err != nil {
			return err
		}

		// execute the given function
		return f(nn)
	})
	return err
}

func (b *bridge) addLinkToContainerHost(
	ctx context.Context,
	link netlink.Link,
	f func(ns.NetNS) error,
) error {
	// retrieve the namespace handle
	curNamespace, err := ns.GetCurrentNS()
	if err != nil {
		return err
	}

	// get the bridge as netlink.Link
	br, err := netlink.LinkByName(b.nameWithoutSeparatorSuffix())
	if err != nil {
		return err
	}

	// assign the bridge to the link as master
	err = attachPort(ctx, link, br, b.kindSpecificCfg().L2Transparency)
	if err != nil {
		return err
	}

	// execute the given function
	return curNamespace.Do(f)
}

func (b *bridge) GetLinkEndpointType() clablinks.LinkEndpointType {
	if b.containerNs != "" {
		return clablinks.LinkEndpointTypeBridgeNS
	}
	return clablinks.LinkEndpointTypeBridge
}

// installIPTablesBridgeFwdRule installs `allow` rule for the traffic routed in and out of the
// bridge
// otherwise, communication over the bridge is not permitted on most systems.
func (b *bridge) installIPTablesBridgeFwdRule(ctx context.Context) (err error) {
	f, err := firewall.NewFirewallClient(ctx)
	if err != nil {
		return err
	}
	log.FromContext(ctx).Debugf(
		"setting up bridge firewall rules using %s as the firewall interface",
		f.Name(),
	)

	for _, r := range bridgeFwdRules(b.nameWithoutSeparatorSuffix()) {
		if err := f.InstallForwardingRules(ctx, &r); err != nil {
			return err
		}
	}

	return nil
}

// deleteIPTablesBridgeFwdRule deletes the rules installIPTablesBridgeFwdRule installed for the
// bridge name.
func deleteIPTablesBridgeFwdRule(ctx context.Context, name string) error {
	f, err := firewall.NewFirewallClient(ctx)
	if err != nil {
		return err
	}

	for _, r := range bridgeFwdRules(name) {
		if err := f.DeleteForwardingRules(ctx, &r); err != nil {
			return err
		}
	}

	return nil
}

func bridgeFwdRules(name string) []definitions.FirewallRule {
	rules := make([]definitions.FirewallRule, 0, 2)
	for _, direction := range []string{definitions.InDirection, definitions.OutDirection} {
		rules = append(rules, definitions.FirewallRule{
			Interface: name,
			Direction: direction,
			Action:    definitions.AcceptAction,
			Comment:   definitions.ContainerlabComment,
			Table:     definitions.FilterTable,
			Chain:     definitions.ForwardChain,
		})
	}

	return rules
}
