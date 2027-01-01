// Copyright 2020 Nokia
// Licensed under the BSD 3-Clause License.
// SPDX-License-Identifier: BSD-3-Clause

package linux

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"github.com/charmbracelet/log"
	"github.com/containernetworking/plugins/pkg/ns"
	clabconstants "github.com/srl-labs/containerlab/constants"
	clablinks "github.com/srl-labs/containerlab/links"
	clabnodes "github.com/srl-labs/containerlab/nodes"
	clabnodesstate "github.com/srl-labs/containerlab/nodes/state"
	clabtypes "github.com/srl-labs/containerlab/types"
	clabutils "github.com/srl-labs/containerlab/utils"
	"github.com/vishvananda/netlink"
)

const (
	generateable     = true
	generateIfFormat = "eth%d"

	// startupConfigFileName is the rendered config file name in the node's lab directory.
	startupConfigFileName = "startup-config"
)

var kindnames = []string{"linux"}

// KindSpecificConfig is the linux kind-specific config, set as keys on the node definition.
type KindSpecificConfig struct {
	// StartupConfigPath is the absolute path inside the container where the rendered
	// startup-config is bind-mounted read-only. Without it the kind renders no config.
	StartupConfigPath string `yaml:"startup-config-path,omitempty" json:"startup-config-path,omitempty"`
}

var kindSpecificConfig clabnodes.KindSpecificConfigSpec[KindSpecificConfig]

func (n *linux) kindSpecificCfg() *KindSpecificConfig { return kindSpecificConfig.Of(n.Cfg) }

// Register registers the node in the NodeRegistry.
func Register(r *clabnodes.NodeRegistry) {
	generateNodeAttributes := clabnodes.NewGenerateNodeAttributes(generateable, generateIfFormat)
	nrea := clabnodes.NewNodeRegistryEntryAttributes(nil, generateNodeAttributes, nil).
		WithKindSpecificConfig(kindSpecificConfig)

	r.Register(kindnames, func() clabnodes.Node {
		return new(linux)
	}, nrea)
}

type linux struct {
	clabnodes.DefaultNode
}

func (*linux) LinkApplyMode(context.Context) clabnodes.LinkApplyMode {
	return clabnodes.LinkApplyModeLive
}

func (n *linux) Init(cfg *clabtypes.NodeConfig, opts ...clabnodes.NodeOption) error {
	// Init DefaultNode
	n.DefaultNode = *clabnodes.NewDefaultNode(n)
	n.Cfg = cfg

	n.StopSignal = clabtypes.SIGKILL

	// linux kind uses `always` as a default restart policy
	// since often they run auxiliary services that might fail because
	// of the wrong configuration or other reasons.
	// Usually we want those services to automatically restart.
	if n.Cfg.RestartPolicy == "" {
		n.Cfg.RestartPolicy = "always"
	}

	for _, o := range opts {
		o(n)
	}

	// make ipv6 enabled on all linux node interfaces
	// but not for the nodes with host network mode, as this is not supported on gh action runners
	if cfg.Sysctls != nil && n.Config().NetworkMode != "host" {
		cfg.Sysctls["net.ipv6.conf.all.disable_ipv6"] = "0"
	}

	// The startup-config-path settings that can never work are rejected while the topology is
	// parsed, so `clab validate` reports them and a deploy fails before it creates anything.
	return n.verifyStartupConfigMount()
}

// PreDeploy renders a startup-config and bind-mounts it when the node asks
// for one. A linux node without startup-config-path is left alone.
func (n *linux) PreDeploy(ctx context.Context, params *clabnodes.PreDeployParams) error {
	if err := n.DefaultNode.PreDeploy(ctx, params); err != nil {
		return err
	}

	return n.mountStartupConfig(ctx)
}

// startupConfigMount is the container path the rendered startup-config is mounted at, and the
// bind that mounts it. A node without startup-config-path asks for no mount.
func (n *linux) startupConfigMount() (dst, bind string) {
	dst = n.kindSpecificCfg().StartupConfigPath
	if dst == "" {
		return "", ""
	}

	return dst, filepath.Join(n.Cfg.LabDir, startupConfigFileName) + ":" + dst + ":ro"
}

// verifyStartupConfigMount reports the startup-config-path values the kind cannot serve, without
// rendering anything.
func (n *linux) verifyStartupConfigMount() error {
	dst, bind := n.startupConfigMount()
	if dst == "" {
		return nil
	}

	if !filepath.IsAbs(dst) {
		return fmt.Errorf(
			"node %q: startup-config-path %q must be an absolute path inside the container",
			n.Cfg.ShortName, dst,
		)
	}

	if n.Cfg.SuppressStartupConfig {
		return fmt.Errorf(
			"node %q: startup-config-path cannot mount the startup-config that "+
				"suppress-startup-config does not generate",
			n.Cfg.ShortName,
		)
	}

	if n.Cfg.StartupConfig == "" {
		return fmt.Errorf(
			"node %q: startup-config-path needs a startup-config",
			n.Cfg.ShortName,
		)
	}

	for _, existing := range n.Cfg.Binds {
		if existing != bind && bindDestination(existing) == dst {
			return fmt.Errorf(
				"node %q: startup-config-path %q is already a bind destination: %q",
				n.Cfg.ShortName, dst, existing,
			)
		}
	}

	return nil
}

// bindDestination returns the container path of a bind string, which is
// /hostpath:/containerpath[:options]. A bind without a container path has none.
func bindDestination(bind string) string {
	elements := strings.SplitN(bind, ":", 3)
	if len(elements) < 2 {
		return ""
	}

	return elements[1]
}

// mountStartupConfig renders the startup-config template into the node's lab directory and adds
// a read-only bind to the path the node chose. GenerateConfig honours enforce-startup-config.
func (n *linux) mountStartupConfig(ctx context.Context) error {
	dst, bind := n.startupConfigMount()
	if dst == "" {
		return nil
	}

	if err := n.verifyStartupConfigMount(); err != nil {
		return err
	}

	content, err := os.ReadFile(n.Cfg.StartupConfig)
	if err != nil {
		return fmt.Errorf(
			"node %q reading startup-config: %w",
			n.Cfg.ShortName, err,
		)
	}

	// Nothing else creates the node lab directory for a linux node, and the rendered config is
	// written into it.
	clabutils.CreateDirectory(n.Cfg.LabDir, clabconstants.PermissionsOpen)

	rendered := filepath.Join(n.Cfg.LabDir, startupConfigFileName)
	if err := n.GenerateConfig(ctx, rendered, string(content)); err != nil {
		return fmt.Errorf(
			"node %q rendering startup-config: %w",
			n.Cfg.ShortName, err,
		)
	}

	// GenerateConfig writes nothing when a config is already in the node's lab directory, and a
	// mount of a missing host path becomes an empty directory in the container, so mount only a
	// file that exists.
	if !clabutils.FileExists(rendered) {
		return nil
	}

	if !slices.Contains(n.Cfg.Binds, bind) {
		n.Cfg.Binds = append(n.Cfg.Binds, bind)
	}

	return nil
}

func (n *linux) Deploy(ctx context.Context, _ *clabnodes.DeployParams) error {
	// Set the "CLAB_INTFS" variable to the number of interfaces
	// Which is required by vrnetlab to determine if all configured interfaces are present
	// such that the internal VM can be started with these interfaces assigned.
	n.Config().Env[clabconstants.ClabEnvIntfs] = strconv.Itoa(len(n.GetEndpoints()))

	cID, err := n.Runtime.CreateContainer(ctx, n.Cfg)
	if err != nil {
		return err
	}
	_, err = n.Runtime.StartContainer(ctx, cID, n)

	n.SetState(clabnodesstate.Deployed)

	return err
}

func (n *linux) PostDeploy(ctx context.Context, _ *clabnodes.PostDeployParams) error {
	log.FromContext(ctx).Debugf("Running postdeploy actions for Linux '%s' node", n.Cfg.ShortName)

	n.disableEth0TxOffload(ctx)

	return n.ReconcileLinkIPs(ctx, nil)
}

// RestoreEndpoints restores parked dataplane interfaces and re-applies declared link IP
// addresses before lifecycle start runs user exec commands, since moving a netdev across
// namespaces flushes its kernel IP configuration.
func (n *linux) RestoreEndpoints(ctx context.Context) error {
	if err := n.DefaultNode.RestoreEndpoints(ctx); err != nil {
		return err
	}

	return n.ReconcileLinkIPs(ctx, nil)
}

type linkIPOp struct {
	iface string
	del   []netip.Prefix
	add   []netip.Prefix
}

func planLinkIPChanges(
	endpoints []clablinks.Endpoint,
	prev map[string]clablinks.EndpointIPs,
) []linkIPOp {
	var ops []linkIPOp

	for _, ep := range endpoints {
		iface := ep.GetIfaceName()
		oldIPs := prev[iface]
		newV4 := ep.GetIPv4Addr()
		newV6 := ep.GetIPv6Addr()

		var op linkIPOp
		if oldIPs.IPv4.IsValid() && oldIPs.IPv4 != newV4 {
			op.del = append(op.del, oldIPs.IPv4)
		}
		if oldIPs.IPv6.IsValid() && oldIPs.IPv6 != newV6 {
			op.del = append(op.del, oldIPs.IPv6)
		}
		if newV4.IsValid() {
			op.add = append(op.add, newV4)
		}
		if newV6.IsValid() {
			op.add = append(op.add, newV6)
		}

		if len(op.del) > 0 || len(op.add) > 0 {
			op.iface = iface
			ops = append(ops, op)
		}
	}

	return ops
}

func prefixToNetlinkAddr(p netip.Prefix) *netlink.Addr {
	return &netlink.Addr{
		IPNet: &net.IPNet{
			IP:   p.Addr().AsSlice(),
			Mask: net.CIDRMask(p.Bits(), p.Addr().BitLen()),
		},
	}
}

type linkNetlinkOps struct {
	linkByName  func(string) (netlink.Link, error)
	addrDel     func(netlink.Link, *netlink.Addr) error
	addrReplace func(netlink.Link, *netlink.Addr) error
}

var defaultLinkNetlinkOps = linkNetlinkOps{
	linkByName:  netlink.LinkByName,
	addrDel:     netlink.AddrDel,
	addrReplace: netlink.AddrReplace,
}

func applyLinkIPOps(
	ctx context.Context,
	nodeName string,
	ops []linkIPOp,
	nl linkNetlinkOps,
) error {
	var errs []error

	for _, op := range ops {
		link, err := nl.linkByName(clabutils.SanitizeInterfaceName(op.iface))
		if _, notFound := err.(netlink.LinkNotFoundError); notFound {
			log.FromContext(ctx).Warn(
				"Skipping link IP configuration for missing interface",
				"node", nodeName,
				"interface", op.iface,
			)
			continue
		}
		if err != nil {
			errs = append(errs, fmt.Errorf(
				"node %q interface %q lookup failed: %w",
				nodeName, op.iface, err,
			))
			continue
		}

		for _, p := range op.del {
			err := nl.addrDel(link, prefixToNetlinkAddr(p))
			if err != nil && !errors.Is(err, syscall.EADDRNOTAVAIL) {
				errs = append(errs, fmt.Errorf(
					"node %q interface %q delete address %s: %w",
					nodeName, op.iface, p, err,
				))
			}
		}

		for _, p := range op.add {
			if err := nl.addrReplace(link, prefixToNetlinkAddr(p)); err != nil {
				errs = append(errs, fmt.Errorf(
					"node %q interface %q set address %s: %w",
					nodeName, op.iface, p, err,
				))
			}
		}
	}

	return errors.Join(errs...)
}

// ReconcileLinkIPs removes stale previously declared link IPs and applies the currently
// declared IPv4/IPv6 prefixes to the node's dataplane interfaces via netlink.
func (n *linux) ReconcileLinkIPs(
	ctx context.Context,
	prev map[string]clablinks.EndpointIPs,
) error {
	ops := planLinkIPChanges(n.GetEndpoints(), prev)
	if len(ops) == 0 {
		return nil
	}

	return n.ExecFunction(ctx, func(ns.NetNS) error {
		return applyLinkIPOps(ctx, n.GetShortName(), ops, defaultLinkNetlinkOps)
	})
}

// Start re-applies the eth0 TX offload fix after a stop/start cycle. The runtime recreates
// the mgmt veth (it is never parked), so its offload settings reset to defaults.
// See disableEth0TxOffload for why TX offload must stay disabled on eth0.
func (n *linux) Start(ctx context.Context) error {
	if err := n.DefaultNode.Start(ctx); err != nil {
		return err
	}

	// DefaultNode.Start no-ops for root-ns and auto-remove nodes; skip the offload fix
	// for them as well, as there is no container netns to adjust.
	if n.ShouldSkipLifecycle() {
		return nil
	}

	n.disableEth0TxOffload(ctx)

	return nil
}

// disableEth0TxOffload disables TX checksum offload on the container's eth0 interface.
// Frames crossing the veth with an offloaded (CHECKSUM_PARTIAL) checksum break consumers
// that bridge or capture traffic on that interface, so the setting is (re-)applied on
// deploy and after every stop/start cycle, when the runtime recreates the mgmt veth.
//
// Nodes running with host network mode are skipped: their eth0 is the host's interface,
// and toggling its offload settings would alter the host networking state.
func (n *linux) disableEth0TxOffload(ctx context.Context) {
	if n.Cfg.NetworkMode == "host" {
		return
	}

	err := n.ExecFunction(ctx, clabutils.NSEthtoolTXOff(ctx, n.GetShortName(), "eth0"))
	if err != nil {
		log.FromContext(ctx).Error(err)
	}
}

func (n *linux) GetImages(_ context.Context) map[string]string {
	images := make(map[string]string)
	images[clabnodes.ImageKey] = n.Cfg.Image

	return images
}

// CheckInterfaceName allows any interface name for linux nodes, but checks
// if eth0 is only used with network-mode=none.
func (n *linux) CheckInterfaceName() error {
	nm := strings.ToLower(n.Cfg.NetworkMode)
	for _, e := range n.Endpoints {
		if e.GetIfaceName() == "eth0" && nm != "none" {
			return fmt.Errorf(
				"eth0 interface name is not allowed for %s node when network mode is not set to none",
				n.Cfg.ShortName,
			)
		}
	}
	return nil
}
