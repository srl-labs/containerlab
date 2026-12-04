// Copyright 2026 Nokia
// Licensed under the BSD 3-Clause License.
// SPDX-License-Identifier: BSD-3-Clause

package sros

// This file holds everything that is specific to the Nokia cVSR (VSR-I as a container). The cVSR
// uses the same SR OS configuration handling as SR-SIM (default config generation, partial and
// full startup configs, SSH keys, license, save over NETCONF). It differs in how the hardware is
// described: the container reads /nokia/config/values.cfg instead of the NOKIA_SROS_* variables,
// and the data interfaces are plain ethN interfaces.

import (
	"context"
	"fmt"
	"net"
	"path/filepath"

	"github.com/charmbracelet/log"
	"github.com/containernetworking/plugins/pkg/ns"
	"github.com/vishvananda/netlink"

	clabconstants "github.com/srl-labs/containerlab/constants"
	clabutils "github.com/srl-labs/containerlab/utils"
)

const (
	// envVSR is set to "1" for nodes that run the cVSR image.
	envVSR = "VSR"
	// envVSRDeploymentModel selects the deployment model of the cVSR (high-packet-touch,
	// queue-scale or route-reflector).
	envVSRDeploymentModel = "VSR_DEPLOYMENT_MODEL"
	// envVSRSecret is the emulated system secret of the node (12-128 characters). It is derived
	// from the node name when not set.
	envVSRSecret = "VSR_SECRET"

	vsrDefaultDeploymentModel = "route-reflector"

	vsrNodeType = "vsr-i"

	// vsrValuesCfgContainerPath is the path where values.cfg must appear inside the container.
	vsrValuesCfgContainerPath = "/nokia/config/values.cfg"
	vsrValuesCfgName          = "values.cfg"

	// the cVSR checks for its license in the flash 3 (cf3).
	vsrLicenseName = "license.txt"
)

// isVSRNode returns true for the cVSR (VSR-I container): node type vsr-i, or an image that carries
// the vsr title label (envVSR is then set by the image inspection in PreDeploy). The node type
// is needed this early because interface names are mapped before the image is inspected.
func (n *sros) isVSRNode() bool {
	return n.Cfg.Env[envVSR] == "1" || canonicalSrosNodeType(n.Cfg.NodeType) == vsrNodeType
}

// vsrMDAs returns the MDA types of the node by MDA slot (the first entry is MDA 1). The MDAs are
// the defaults of the vsr-i chassis type (integratedSrosDefaultComponents), overridden by the
// components of the node or by NOKIA_SROS_MDA_<slot> variables, like for any integrated chassis.
// For example:
//
//	components:
//	  - mda:
//	      - slot: 1
//	        type: m20-v
//	      - slot: 2
//	        type: isa-tunnel-v
func (n *sros) vsrMDAs() ([]string, error) {
	def, _ := integratedSrosDefault(vsrNodeType)
	override := n.componentForConfig(n.integratedComponentOverride())
	mdas := mergeIntegratedMdas(def.mdas, override.MDA)

	types := make([]string, 0, len(mdas))

	for i, m := range mdas {
		if m.Slot != i+1 {
			return nil, fmt.Errorf("node %q: the MDAs of a cVSR have to use the consecutive "+
				"slots 1..%d, MDA slot %d is missing", n.Cfg.ShortName, len(mdas), i+1)
		}

		types = append(types, m.Type)
	}

	if err := checkVSRMDAs(types); err != nil {
		return nil, fmt.Errorf("node %q: %w", n.Cfg.ShortName, err)
	}

	return types, nil
}

// vsrMappedInterfaceName maps an SR OS port name (1/<mda>/<port>) to the ethN interface.
func (n *sros) vsrMappedInterfaceName(ifName string) (string, error) {
	mdas, err := n.vsrMDAs()
	if err != nil {
		return "", err
	}

	idx, err := vsrPortToIndex(mdas, ifName)
	if err != nil {
		return "", err
	}

	return fmt.Sprintf("eth%d", idx), nil
}

// vsrCheckInterfaceNames validates the data interfaces of the node.
func (n *sros) vsrCheckInterfaceNames() error {
	if _, err := vsrDataInterfaces(n.endpointNames()); err != nil {
		return fmt.Errorf("node %q: %w", n.Cfg.ShortName, err)
	}

	return nil
}

func (n *sros) endpointNames() []string {
	names := make([]string, 0, len(n.Endpoints))

	for _, ep := range n.Endpoints {
		names = append(names, ep.GetIfaceName())
	}

	return names
}

// setupVSR creates the files the cVSR needs in addition to what SR-SIM creates: the license in
// cf3 and values.cfg.
func (n *sros) setupVSR(ctx context.Context) error {
	cf3Path := filepath.Join(n.Cfg.LabDir, n.Cfg.Env[envNokiaSrosSlot], configCf3)

	if n.Cfg.License != "" {
		dst := filepath.Join(cf3Path, vsrLicenseName)

		if err := clabutils.CopyFile(ctx, n.Cfg.License, dst,
			clabconstants.PermissionsFileDefault); err != nil {
			return fmt.Errorf("copying license %q to %q: %w", n.Cfg.License, dst, err)
		}
	}

	params, err := n.vsrValuesParams()
	if err != nil {
		return err
	}

	values, err := buildVSRValues(params)
	if err != nil {
		return fmt.Errorf("node %q: %w", n.Cfg.ShortName, err)
	}

	valuesPath := filepath.Join(n.Cfg.LabDir, vsrValuesCfgName)
	if err := clabutils.CreateFile(valuesPath, string(values)); err != nil {
		return fmt.Errorf("writing values.cfg: %w", err)
	}

	n.Cfg.Binds = append(n.Cfg.Binds, fmt.Sprint(valuesPath, ":", vsrValuesCfgContainerPath))

	log.FromContext(ctx).Debug("Generated VSR values.cfg", "node", n.Cfg.ShortName, "path", valuesPath)

	return nil
}

// vsrValuesParams collects the inputs for values.cfg from the node configuration.
func (n *sros) vsrValuesParams() (vsrValuesParams, error) {
	var p vsrValuesParams

	p.Hostname = n.Cfg.ShortName

	// The router reads its management address from values.cfg at boot, before the container
	// runtime assigns one, so the address has to be known up front.
	if n.Cfg.MgmtIPv4Address == "" {
		return p, fmt.Errorf("node %q: a cVSR requires a static management address, "+
			"set mgmt-ipv4 for the node", n.Cfg.ShortName)
	}

	prefixLen := n.Cfg.MgmtIPv4PrefixLength

	if n.Mgmt != nil {
		if _, subnet, err := net.ParseCIDR(n.Mgmt.IPv4Subnet); err == nil && prefixLen == 0 {
			prefixLen, _ = subnet.Mask.Size()
		}

		p.MgmtGw = n.Mgmt.IPv4Gw
	}

	if prefixLen == 0 {
		return p, fmt.Errorf("node %q: can not determine the management prefix length",
			n.Cfg.ShortName)
	}

	p.MgmtIPv4 = fmt.Sprintf("%s/%d", n.Cfg.MgmtIPv4Address, prefixLen)

	ifaces, err := vsrDataInterfaces(n.endpointNames())
	if err != nil {
		return p, fmt.Errorf("node %q: %w", n.Cfg.ShortName, err)
	}

	p.DataIfaces = ifaces

	if p.MDAs, err = n.vsrMDAs(); err != nil {
		return p, err
	}

	p.Model = n.Cfg.Env[envVSRDeploymentModel]
	if p.Model == "" {
		p.Model = vsrDefaultDeploymentModel
	}

	secret, _ := vsrDeriveIdentity(n.Cfg.LongName)

	p.Secret = n.Cfg.Env[envVSRSecret]
	if p.Secret == "" {
		p.Secret = secret
	}

	p.BaseMAC = n.Cfg.Env[envNokiaSrosSystemBaseMac]

	if n.Cfg.DNS != nil {
		if len(n.Cfg.DNS.Servers) > 0 {
			p.DNSPrimary = n.Cfg.DNS.Servers[0]
		}

		if len(n.Cfg.DNS.Search) > 0 {
			p.DNSDomain = n.Cfg.DNS.Search[0]
		}
	}

	return p, nil
}

// disableHostVethTxOffload disables TX checksum offload on the host end of the management veth.
//
// SR OS reads eth0 through a raw packet socket. Frames that the host kernel sends with an
// offloaded (CHECKSUM_PARTIAL) TCP checksum are dropped by it, so TCP connections from the host
// (SSH, NETCONF, gNMI) to the node time out while ICMP keeps working. Containerlab already turns
// the offload off on the host end of the veth pairs it creates for data links, but the
// management veth is created by the container runtime, so it is handled here.
func (n *sros) disableHostVethTxOffload(ctx context.Context) {
	if n.Cfg.NetworkMode == "host" || n.Cfg.IsRootNamespaceBased {
		return
	}

	var peerIdx int

	// look up the ifindex of the veth peer (the host end) from within the node's namespace.
	err := n.ExecFunction(ctx, func(ns.NetNS) error {
		l, err := netlink.LinkByName("eth0")
		if err != nil {
			return err
		}

		peerIdx = l.Attrs().ParentIndex

		return nil
	})
	if err != nil {
		log.FromContext(ctx).Warn("failed to look up the host end of the management veth",
			"node", n.Cfg.ShortName, "error", err)

		return
	}

	hostLink, err := netlink.LinkByIndex(peerIdx)
	if err != nil {
		log.FromContext(ctx).Warn("failed to find the host end of the management veth",
			"node", n.Cfg.ShortName, "ifindex", peerIdx, "error", err)

		return
	}

	if err := clabutils.EthtoolTXOff(hostLink.Attrs().Name); err != nil {
		log.FromContext(ctx).Warn("failed to disable TX checksum offload on the host end of the management veth",
			"node", n.Cfg.ShortName, "interface", hostLink.Attrs().Name, "error", err)

		return
	}

	log.FromContext(ctx).Debug("disabled TX checksum offload on the host end of the management veth",
		"node", n.Cfg.ShortName, "interface", hostLink.Attrs().Name)
}
