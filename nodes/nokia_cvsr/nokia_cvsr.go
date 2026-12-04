// Copyright 2026 Nokia
// Licensed under the BSD 3-Clause License.
// SPDX-License-Identifier: BSD-3-Clause

// Package nokia_cvsr implements the nokia_cvsr kind: the Nokia Virtualized Service Router
// (VSR-I) running as a single container (cVSR), as described in the "VSR CNF Installation and
// Setup Guide", chapter "Podman or Docker for VSR RRs".
package nokia_cvsr

import (
	"context"
	"fmt"
	"net"
	"path/filepath"
	"strings"
	"time"

	"github.com/charmbracelet/log"
	"github.com/containernetworking/plugins/pkg/ns"
	"github.com/vishvananda/netlink"

	clabconstants "github.com/srl-labs/containerlab/constants"
	clabexec "github.com/srl-labs/containerlab/exec"
	clabnodes "github.com/srl-labs/containerlab/nodes"
	clabruntime "github.com/srl-labs/containerlab/runtime"
	clabtypes "github.com/srl-labs/containerlab/types"
	clabutils "github.com/srl-labs/containerlab/utils"
)

const (
	generateable     = true
	generateIfFormat = "eth%d"

	// Environment variables that tune the node. They are consumed by containerlab and are not
	// interpreted by the container.
	envMDA             = "NOKIA_CVSR_MDA"              // comma separated MDA types
	envDeploymentModel = "NOKIA_CVSR_DEPLOYMENT_MODEL" // high-packet-touch|queue-scale|route-reflector
	envSecret          = "NOKIA_CVSR_SECRET"           // emulated system secret
	envBaseMAC         = "NOKIA_CVSR_BASE_MAC"         // system base MAC address

	// Paths inside the container.
	valuesCfgDst = "/nokia/config/values.cfg"
	cf1Dst       = "/home/sros/flash1"
	cf2Dst       = "/home/sros/flash2"
	cf3Dst       = "/home/sros/flash3"

	// Paths in the node's lab directory.
	valuesCfgName  = "values.cfg"
	cfgDirName     = "config"
	licenseName    = "license.txt"
	startupCfgName = "config.cfg"

	// the guide uses 24 GB in all examples.
	defaultMemory = "24gb"

	readyTimeout = 3 * time.Minute
	retryTimer   = 2 * time.Second
	// the SR OS processes run as "both" (control and data plane in one process) in a VSR-I.
	readyCmd = `/usr/bin/pgrep -f ^/opt/nokia/both`
)

var (
	kindNames          = []string{"nokia_cvsr"}
	defaultCredentials = clabnodes.NewCredentials("admin", "admin")
)

// Register registers the node in the NodeRegistry.
func Register(r *clabnodes.NodeRegistry) {
	generateNodeAttributes := clabnodes.NewGenerateNodeAttributes(generateable, generateIfFormat)
	nrea := clabnodes.NewNodeRegistryEntryAttributes(defaultCredentials, generateNodeAttributes, nil)

	r.Register(kindNames, func() clabnodes.Node {
		return new(nokiaCvsr)
	}, nrea)
}

type nokiaCvsr struct {
	clabnodes.DefaultNode
}

func (n *nokiaCvsr) Init(cfg *clabtypes.NodeConfig, opts ...clabnodes.NodeOption) error {
	// Init DefaultNode
	n.DefaultNode = *clabnodes.NewDefaultNode(n)
	n.Cfg = cfg

	// The router boots without a license but reboots after 60 minutes.
	n.LicensePolicy = clabtypes.LicensePolicyRequired

	n.InterfaceHelp = fmt.Sprintf("1/<mda>/<port> (e.g. 1/1/1) or eth1..eth%d, without gaps",
		maxM20vMDAs*portsPerM20v)
	// SR OS port names (1/1/1) are mapped to the Linux interface the port is attached to.
	n.InterfaceRegexp = portAliasRegexp
	n.InterfaceMappedPrefix = "eth"
	n.FirstDataIfIndex = 1

	if n.Cfg.Memory == "" {
		n.Cfg.Memory = defaultMemory
	}

	if n.Cfg.Env == nil {
		n.Cfg.Env = map[string]string{}
	}

	for _, o := range opts {
		o(n)
	}

	return nil
}

// CalculateInterfaceIndex maps a port name (1/<mda>/<port>) to the index of its ethN interface.
func (n *nokiaCvsr) CalculateInterfaceIndex(ifName string) (int, error) {
	mdas := n.Cfg.Env[envMDA]
	if mdas == "" {
		mdas = defaultMDAs
	}

	return portAliasToIndex(parseMDAs(mdas), ifName)
}

// CheckInterfaceName validates the data interface names of the node.
func (n *nokiaCvsr) CheckInterfaceName() error {
	if err := n.DefaultNode.CheckInterfaceName(); err != nil {
		return err
	}

	if _, err := dataInterfaces(n.endpointNames()); err != nil {
		return fmt.Errorf("node %q: %w", n.Cfg.ShortName, err)
	}

	return nil
}

func (n *nokiaCvsr) endpointNames() []string {
	names := make([]string, 0, len(n.Endpoints))

	for _, ep := range n.Endpoints {
		names = append(names, ep.GetIfaceName())
	}

	return names
}

// PreDeploy prepares the flash directories, license, startup config and values.cfg of the node.
func (n *nokiaCvsr) PreDeploy(ctx context.Context, params *clabnodes.PreDeployParams) error {
	labDir := n.Cfg.LabDir

	cfDirs := map[string]string{}
	for i, dst := range []string{cf1Dst, cf2Dst, cf3Dst} {
		d := filepath.Join(labDir, fmt.Sprintf("cf%d", i+1))
		clabutils.CreateDirectory(d, clabconstants.PermissionsOpen)
		cfDirs[dst] = d
	}

	cfgDir := filepath.Join(labDir, cfgDirName)
	clabutils.CreateDirectory(cfgDir, clabconstants.PermissionsOpen)

	// license -> cf3:/license.txt
	if n.Cfg.License != "" {
		dst := filepath.Join(cfDirs[cf3Dst], licenseName)
		if err := clabutils.CopyFile(ctx, n.Cfg.License, dst,
			clabconstants.PermissionsFileDefault); err != nil {
			return fmt.Errorf("copying license %q to %q: %w", n.Cfg.License, dst, err)
		}
	}

	// startup config -> cf3:/config.cfg. An existing config is kept (it may contain changes the
	// user saved on the node) unless enforce-startup-config is set.
	if n.Cfg.StartupConfig != "" {
		dst := filepath.Join(cfDirs[cf3Dst], startupCfgName)

		if !clabutils.FileExists(dst) || n.Cfg.EnforceStartupConfig {
			// containerlab has already resolved the path to an absolute one
			src := n.Cfg.StartupConfig
			if err := clabutils.CopyFile(ctx, src, dst,
				clabconstants.PermissionsFileDefault); err != nil {
				return fmt.Errorf("copying startup-config %q to %q: %w", src, dst, err)
			}
		}
	}

	// values.cfg
	vp, err := n.valuesParams()
	if err != nil {
		return err
	}

	values, err := buildValues(vp)
	if err != nil {
		return fmt.Errorf("node %q: %w", n.Cfg.ShortName, err)
	}

	valuesPath := filepath.Join(cfgDir, valuesCfgName)
	if err := clabutils.CreateFile(valuesPath, string(values)); err != nil {
		return err
	}

	n.Cfg.Binds = append(n.Cfg.Binds,
		fmt.Sprint(valuesPath, ":", valuesCfgDst),
		fmt.Sprint(cfDirs[cf1Dst], ":", cf1Dst),
		fmt.Sprint(cfDirs[cf2Dst], ":", cf2Dst),
		fmt.Sprint(cfDirs[cf3Dst], ":", cf3Dst),
	)

	return nil
}

// valuesParams collects the inputs for values.cfg from the node configuration.
func (n *nokiaCvsr) valuesParams() (valuesParams, error) {
	var p valuesParams

	p.Hostname = n.Cfg.ShortName

	// The router reads its management address from values.cfg at boot, before the container
	// runtime assigns one, so the address has to be known up front.
	if n.Cfg.MgmtIPv4Address == "" {
		return p, fmt.Errorf("node %q: kind %s requires a static management address, "+
			"set mgmt-ipv4 for the node", n.Cfg.ShortName, kindNames[0])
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

	ifaces, err := dataInterfaces(n.endpointNames())
	if err != nil {
		return p, fmt.Errorf("node %q: %w", n.Cfg.ShortName, err)
	}

	p.DataIfaces = ifaces

	mdas := n.Cfg.Env[envMDA]
	if mdas == "" {
		mdas = defaultMDAs
	}

	p.MDAs = parseMDAs(mdas)
	p.Model = n.Cfg.Env[envDeploymentModel]

	secret, mac := deriveIdentity(n.Cfg.LongName)

	p.Secret = n.Cfg.Env[envSecret]
	if p.Secret == "" {
		p.Secret = secret
	}

	p.BaseMAC = n.Cfg.Env[envBaseMAC]
	if p.BaseMAC == "" {
		p.BaseMAC = mac
	}

	return p, nil
}

// PostDeploy applies the management veth workaround.
func (n *nokiaCvsr) PostDeploy(ctx context.Context, params *clabnodes.PostDeployParams) error {
	if err := n.DefaultNode.PostDeploy(ctx, params); err != nil {
		return err
	}

	n.disableHostVethTxOffload(ctx)

	return nil
}

// Start re-applies the workaround after a stop/start cycle, when the runtime recreates the
// management veth.
func (n *nokiaCvsr) Start(ctx context.Context) error {
	if err := n.DefaultNode.Start(ctx); err != nil {
		return err
	}

	if n.ShouldSkipLifecycle() {
		return nil
	}

	n.disableHostVethTxOffload(ctx)

	return nil
}

// disableHostVethTxOffload disables TX checksum offload on the host end of the management veth.
//
// SR OS reads eth0 through a raw packet socket. Frames that the host kernel sends with an
// offloaded (CHECKSUM_PARTIAL) TCP checksum are dropped by it, so TCP connections from the host
// (SSH, NETCONF, gNMI) to the node time out while ICMP keeps working. Containerlab already turns
// the offload off on the host end of the veth pairs it creates for data links, but the
// management veth is created by the container runtime, so it is handled here.
func (n *nokiaCvsr) disableHostVethTxOffload(ctx context.Context) {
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

// Ready waits for the SR OS process to be running in the container.
func (n *nokiaCvsr) Ready(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, readyTimeout)
	defer cancel()

	cmd, err := clabexec.NewExecCmdFromString(readyCmd)
	if err != nil {
		return err
	}

	log.FromContext(ctx).Debug("Waiting for the cVSR to boot...", "node", n.Cfg.ShortName)

	var lastErr error

	for {
		select {
		case <-ctx.Done():
			return fmt.Errorf("timed out waiting for node %s to boot: %v",
				n.Cfg.ShortName, lastErr)
		default:
		}

		// a container that exited will never become ready; fail early and point at the logs.
		switch n.GetContainerStatus(ctx) {
		case clabruntime.Stopped, clabruntime.NotFound:
			return fmt.Errorf("container of node %s exited while waiting for it to boot, "+
				"check its logs and cf3/bootlog.txt in the node directory", n.Cfg.ShortName)
		default:
		}

		res, err := n.RunExec(ctx, cmd)

		switch {
		case err != nil:
			lastErr = err
		case res != nil && res.GetReturnCode() == 0:
			log.FromContext(ctx).Debug("cVSR is running", "node", n.Cfg.ShortName)

			return nil
		case res != nil:
			lastErr = fmt.Errorf("%s", strings.ReplaceAll(res.String(), "\n", "; "))
		}

		time.Sleep(retryTimer)
	}
}

func (n *nokiaCvsr) GetImages(_ context.Context) map[string]string {
	return map[string]string{
		clabnodes.ImageKey: n.Cfg.Image,
	}
}
