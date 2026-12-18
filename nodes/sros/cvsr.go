// Copyright 2026 Nokia
// Licensed under the BSD 3-Clause License.
// SPDX-License-Identifier: BSD-3-Clause

package sros

// This file holds what is specific to the nokia_cvsr kind (VSR-I as a container). A cVSR node is
// an *sros with cvsrPlatform, so it shares the SR-SIM configuration handling (default config,
// partial and full startup configs, SSH keys, TLS, save over NETCONF). It differs in how the
// hardware is described: the container reads /nokia/config/values.cfg instead of the
// NOKIA_SROS_* variables, and the data interfaces are plain ethN interfaces.

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/charmbracelet/log"

	clabconstants "github.com/srl-labs/containerlab/constants"
	clabnodes "github.com/srl-labs/containerlab/nodes"
	clabtypes "github.com/srl-labs/containerlab/types"
	clabutils "github.com/srl-labs/containerlab/utils"
)

const (
	vsrImageTitle = "vsr"
	vsrNodeType   = "vsr-i"

	// envVSRDeploymentModel selects the deployment model of the cVSR (high-packet-touch,
	// queue-scale or route-reflector).
	envVSRDeploymentModel = "VSR_DEPLOYMENT_MODEL"
	// envVSRSecret is the emulated system secret of the node (12-128 characters).
	envVSRSecret = "VSR_SECRET"
	// envVSRBaseMAC is the system base MAC address of the node.
	envVSRBaseMAC = "VSR_BASE_MAC"
	// envVSRControlCores is the number of CPU cores for the control plane
	// (system.cpus.controlCores).
	envVSRControlCores = "VSR_CONTROL_CORES"
	// envVSRDispatcherCores is the number of dispatcher cores, 0 or 1
	// (system.cpus.dispatcherCores).
	envVSRDispatcherCores = "VSR_DISPATCHER_CORES"

	vsrDefaultDeploymentModel = "route-reflector"

	vsrValuesCfgName    = "values.cfg"
	vsrValuesCfgCtrPath = "/nokia/config/values.cfg"
	vsrLicenseName      = "license.txt"
	vsrBofName          = "bof.cfg"

	cvsrMemoryDefault = "24gb"
	// cvsrMinCPUs is the smallest cpu-set a cVSR node boots with. The cVSR polls on every CPU
	// it can see, so each node needs CPUs of its own.
	cvsrMinCPUs = 2
	// cvsrMaxCPUs is the largest cpu-set the VSR CNF guide allows.
	cvsrMaxCPUs = 62

	// cvsrDefaultVersion is the SR OS version assumed when the image has no version label.
	cvsrDefaultVersion = "26.10.R1"

	readyCmdVSR    = "/opt/nokia/startup_probe"
	livenessCmdVSR = "/opt/nokia/liveness_probe"
)

var (
	cvsrKindNames = []string{"nokia_cvsr"}

	// vsrDefaultMDAs are the MDAs of a node without components, by MDA slot.
	vsrDefaultMDAs = []string{vsrMDAm20v, "isa-tunnel-v"}

	vsrInterfaceHelp = `The format of the interface name need to be one of:
	  SR OS port names of the VSR-I, 1/<mda>/<port>, e.g. 1/1/3 or 1/2/1
	  The mapped Linux interface names, eth1..eth80, where the ports of the m20-v MDAs are
	  numbered in order: 1/1/1..1/1/20 are eth1..eth20, the next m20-v MDA starts at eth21`

	cvsrPlatform = &srosPlatform{
		kind:            cvsrKindNames[0],
		productName:     "cVSR",
		imageTitle:      vsrImageTitle,
		readyTimeout:    3 * time.Minute,
		readyProbes:     []readyProbe{{cmd: readyCmdVSR, label: "STARTUP PROBE"}},
		interfaceHelp:   vsrInterfaceHelp,
		linkApplyMode:   clabnodes.LinkApplyModeRecreate,
		fallbackVersion: cvsrDefaultVersion,
		cvsr:            true,
		preferIPv4Mgmt:  true,
		checkDeploy:     cvsrCheckDeploy,
		onEndpoints:     cvsrOnEndpoints,
		beforeStart:     cvsrBeforeStart,
	}
)

// cvsrCheckDeploy applies the cVSR host and address checks from CheckDeploymentConditions.
func cvsrCheckDeploy(n *sros, ctx context.Context) error {
	// During apply, containerlab IPAM has not allocated addresses yet.
	// The holder checks the address again after allocation.
	if n.Mgmt == nil || n.Mgmt.Network == "bridge" ||
		n.Mgmt.IPAM.Provider == clabtypes.IPAMProviderRuntime {
		if err := n.checkCVSRMgmtAddress(); err != nil {
			return err
		}
	}

	return n.checkCVSRHost(ctx)
}

// cvsrOnEndpoints starts the cVSR once its dataplane links exist. Deploy only creates the
// network namespace holder.
func cvsrOnEndpoints(n *sros, ctx context.Context) error {
	if !n.cvsrPendingStart {
		return nil
	}

	return n.startStagedCVSR(ctx)
}

// cvsrBeforeStart brings the network namespace holder up and restores parked links into it
// before the image entrypoint runs.
func cvsrBeforeStart(n *sros, ctx context.Context) error {
	holder := n.cvsrNetns(ctx)
	if holder == nil || n.ShouldSkipLifecycle() {
		return nil
	}

	if err := holder.EnsureRunning(ctx, n.Cfg.ShortName); err != nil {
		return err
	}

	// The native entrypoint must see parked links on the first boot attempt.
	return n.RestoreEndpoints(ctx)
}

func registerCVSR(r *clabnodes.NodeRegistry) {
	nrea := clabnodes.NewNodeRegistryEntryAttributes(
		defaultCredentials,
		clabnodes.NewGenerateNodeAttributes(generateable, "eth%d"),
		&clabnodes.PlatformAttrs{ScrapliPlatformName: scrapliPlatformName},
	).WithKindSpecificConfig(kindSpecificConfig)

	r.Register(cvsrKindNames, func() clabnodes.Node {
		return &sros{platform: cvsrPlatform}
	}, nrea)
}

func (n *sros) initCVSR(cfg *clabtypes.NodeConfig, opts ...clabnodes.NodeOption) error {
	n.DefaultNode = *clabnodes.NewDefaultNode(n)
	n.HostRequirements.SSSE3 = true
	n.HostRequirements.MinAvailMemoryGb = 4
	n.HostRequirements.MinAvailMemoryGbFailAction = clabtypes.FailBehaviourLog

	n.LicensePolicy = clabtypes.LicensePolicyRequired

	n.Cfg = cfg

	n.InterfaceHelp = vsrInterfaceHelp
	n.InterfaceRegexp = vsrPortRegexp

	for _, o := range opts {
		o(n)
	}

	if n.Cfg.User == "" {
		n.Cfg.User = "0:0"
	}

	if n.Cfg.Env == nil {
		n.Cfg.Env = map[string]string{}
	}

	n.userEnv = maps.Clone(n.Cfg.Env)

	maps.Copy(n.Cfg.Sysctls, srosSysctl)

	if n.Cfg.Certificate.Issue == nil {
		n.Cfg.Certificate.Issue = new(false)
	}

	if n.Cfg.Memory == "" {
		n.Cfg.Memory = cvsrMemoryDefault
	}

	if n.Cfg.Healthcheck == nil {
		n.Cfg.Healthcheck = &clabtypes.HealthcheckConfig{
			Test:        []string{"CMD", livenessCmdVSR},
			Interval:    10,
			Timeout:     5,
			Retries:     3,
			StartPeriod: int(cvsrPlatform.readyTimeout.Seconds()),
		}
	}

	if n.Cfg.NodeType != "" && canonicalSrosNodeType(n.Cfg.NodeType) != vsrNodeType {
		return fmt.Errorf("node %q: kind %s does not take a type", n.Cfg.ShortName, n.Cfg.Kind)
	}

	n.Cfg.NodeType = vsrNodeType

	if err := n.validateCVSRConfig(); err != nil {
		return err
	}

	n.netnsNode = new(clabnodes.NetnsHolder)
	return n.netnsNode.Init(n.cvsrNetnsConfig(), clabnodes.WithRuntime(n.Runtime))
}

// validateCVSRConfig rejects the SR-SIM settings that do not apply to a cVSR, before any file
// is written.
func (n *sros) validateCVSRConfig() error {
	name := n.Cfg.ShortName
	kc := n.kindSpecificCfg()

	if n.Cfg.Entrypoint != "" {
		return fmt.Errorf("node %q: a cVSR must use its image entrypoint", name)
	}

	if mode := n.Cfg.NetworkMode; mode != "" && mode != "bridge" {
		return fmt.Errorf("node %q: a cVSR needs its own management network namespace; "+
			"network-mode %q is not supported", name, mode)
	}

	if err := checkCVSRCPUSet(n.Cfg.CPUSet); err != nil {
		return fmt.Errorf("node %q: %w", name, err)
	}

	// hyper-threading is unknown here, checkCVSRCPUTuning runs again with the host's at deploy.
	if _, _, err := n.cvsrCPUTuning(false); err != nil {
		return fmt.Errorf("node %q: %w", name, err)
	}

	if kc.ConfigMode != "" && kc.ConfigMode != ConfigModeModelDriven {
		return fmt.Errorf("node %q: a cVSR supports config-mode %s only", name,
			ConfigModeModelDriven)
	}

	if kc.SFM != "" {
		return fmt.Errorf("node %q: a cVSR has no SFM", name)
	}

	if len(kc.Components) > 1 {
		return fmt.Errorf("node %q: a cVSR takes a single component with its MDAs", name)
	}

	for _, c := range kc.Components {
		slot := strings.ToUpper(strings.TrimSpace(c.Slot))
		if (slot != "" && slot != slotAName) || c.Type != "" || len(c.XIOM) > 0 || len(c.Env) > 0 {
			return fmt.Errorf("node %q: a cVSR component takes only the mda list", name)
		}
	}

	for k := range n.Cfg.Env {
		if strings.HasPrefix(k, "NOKIA_SROS_") {
			return fmt.Errorf("node %q: the cVSR does not use the SR-SIM variable %s", name, k)
		}
	}

	if mac := n.Cfg.Env[envVSRBaseMAC]; mac != "" {
		if hw, err := net.ParseMAC(mac); err != nil || len(hw) != 6 {
			return fmt.Errorf("node %q: %s %q is not a 6-byte MAC address", name,
				envVSRBaseMAC, mac)
		}
	}

	if model := n.Cfg.Env[envVSRDeploymentModel]; !slices.Contains(
		vsrValidDeploymentModels,
		model,
	) {
		return fmt.Errorf("node %q: invalid deployment model %q, valid values are %q", name,
			model, vsrValidDeploymentModels[1:])
	}

	if secret := n.Cfg.Env[envVSRSecret]; secret != "" && !vsrSecretRegexp.MatchString(secret) {
		return fmt.Errorf("node %q: invalid emulated system secret: must be 12-128 characters "+
			"out of a-z A-Z 0-9 !@#$%%^&*", name)
	}

	if _, err := n.cvsrMDAs(); err != nil {
		return err
	}

	return nil
}

// checkCVSRMgmtAddress checks that the node has a management address. The cVSR reads it from
// values.cfg at boot, so it has to be known before the container is created. The containerlab
// IPAM allocates it when the node does not set mgmt-ipv4; the runtime IPAM does not.
func (n *sros) checkCVSRMgmtAddress() error {
	if n.Cfg.MgmtIPv4Address == "" {
		return fmt.Errorf("node %q: the cVSR needs its management address before it starts, "+
			"but none was allocated: set mgmt-ipv4 for the node, or use the containerlab "+
			"IPAM provider for the management network", n.Cfg.ShortName)
	}

	return nil
}

// checkCVSRCPUSet checks that the node is pinned to enough CPUs.
func checkCVSRCPUSet(cpuSet string) error {
	if cpuSet == "" {
		return fmt.Errorf("a cVSR requires a cpu-set of at least %d CPUs that no other "+
			"cVSR node uses, e.g. cpu-set: 2-3", cvsrMinCPUs)
	}

	cpus, err := parseCPUSet(cpuSet)
	if err != nil {
		return err
	}

	if len(cpus) < cvsrMinCPUs {
		return fmt.Errorf("a cVSR requires a cpu-set of at least %d CPUs, got %q",
			cvsrMinCPUs, cpuSet)
	}

	if len(cpus) > cvsrMaxCPUs {
		return fmt.Errorf("a cVSR supports a cpu-set of at most %d CPUs, got %d in %q",
			cvsrMaxCPUs, len(cpus), cpuSet)
	}

	return nil
}

// cvsrCPUTuning returns the control and dispatcher cores set with VSR_CONTROL_CORES and
// VSR_DISPATCHER_CORES, 0 when unset. It applies the rules of the cVSR entrypoint, which ignores
// controlCores when it is not below the number of cores of the cpu-set; on a host with
// hyper-threading (ht) it counts half the CPUs.
func (n *sros) cvsrCPUTuning(ht bool) (control, dispatcher int, err error) {
	if v := n.Cfg.Env[envVSRControlCores]; v != "" {
		if control, err = strconv.Atoi(v); err != nil || control < 1 {
			return 0, 0, fmt.Errorf("%s %q must be a positive integer", envVSRControlCores, v)
		}

		cpus, err := parseCPUSet(n.Cfg.CPUSet)
		if err != nil {
			return 0, 0, err
		}

		cores, note := len(cpus), ""
		if ht {
			cores, note = cores/2, " with hyper-threading, half the CPUs of the cpu-set"
		}

		if control >= cores {
			return 0, 0, fmt.Errorf("%s (%d) must be less than the number of cores of the "+
				"cpu-set %q (%d%s)", envVSRControlCores, control, n.Cfg.CPUSet, cores, note)
		}
	}

	if v := n.Cfg.Env[envVSRDispatcherCores]; v != "" {
		if dispatcher, err = strconv.Atoi(v); err != nil || dispatcher < 0 || dispatcher > 1 {
			return 0, 0, fmt.Errorf("%s %q must be 0 or 1", envVSRDispatcherCores, v)
		}
	}

	return control, dispatcher, nil
}

// cvsrMaxCPUID is the largest CPU id a cpu-set may name. It bounds the expansion of ranges, and
// is far above the CPU count of the hosts containerlab runs on.
const cvsrMaxCPUID = 8191

// parseCPUSet returns the CPUs of a cpuset list such as "0-3,8".
func parseCPUSet(s string) (map[int]struct{}, error) {
	cpus := map[int]struct{}{}

	for part := range strings.SplitSeq(s, ",") {
		part = strings.TrimSpace(part)
		lo, hi, isRange := strings.Cut(part, "-")

		first, err := strconv.Atoi(lo)
		if err != nil {
			return nil, fmt.Errorf("invalid cpu-set %q", s)
		}

		last := first
		if isRange {
			if last, err = strconv.Atoi(hi); err != nil || last < first {
				return nil, fmt.Errorf("invalid cpu-set %q", s)
			}
		}

		if last > cvsrMaxCPUID {
			return nil, fmt.Errorf("invalid cpu-set %q, CPU ids go up to %d", s, cvsrMaxCPUID)
		}

		for c := first; c <= last; c++ {
			cpus[c] = struct{}{}
		}
	}

	return cpus, nil
}

// CheckLabConditions checks that the cpu-sets of the cVSR nodes of the lab do not overlap, and
// warns about missing kernel modules. It runs before any node of the lab is created.
func (n *sros) CheckLabConditions(nodes map[string]clabnodes.Node) error {
	if !n.plat().cvsr {
		return nil
	}

	if err := n.checkCVSRCPUSetOverlap(nodes); err != nil {
		return err
	}

	n.warnCVSRLab(nodes)

	return nil
}

// warnCVSRLab warns about missing kernel modules. Every cVSR node runs the lab checks, so only
// the first cVSR node of the lab warns.
func (n *sros) warnCVSRLab(nodes map[string]clabnodes.Node) {
	for _, name := range slices.Sorted(maps.Keys(nodes)) {
		cfg := nodes[name].Config()
		if cfg.Kind != n.Cfg.Kind {
			continue
		}

		if cfg.ShortName == n.Cfg.ShortName {
			warnCVSRKernelModules()
		}

		return
	}
}

// checkCVSRCPUSetOverlap returns an error when another cVSR node of the lab shares a CPU with
// this node: the cVSR polls on its CPUs, and the node that loses the CPUs never brings its
// IOM up.
func (n *sros) checkCVSRCPUSetOverlap(nodes map[string]clabnodes.Node) error {
	mine, err := parseCPUSet(n.Cfg.CPUSet)
	if err != nil {
		return err
	}

	for _, name := range slices.Sorted(maps.Keys(nodes)) {
		other := nodes[name].Config()
		if other.ShortName == n.Cfg.ShortName || other.Kind != n.Cfg.Kind {
			continue
		}

		theirs, err := parseCPUSet(other.CPUSet)
		if err != nil {
			continue
		}

		for c := range mine {
			if _, ok := theirs[c]; ok {
				return fmt.Errorf("nodes %q and %q share CPU %d; every cVSR node needs a "+
					"cpu-set of its own", n.Cfg.ShortName, other.ShortName, c)
			}
		}
	}

	return nil
}

// cvsrMDAs returns the MDA types of the node by MDA slot (the first entry is MDA 1). The mda
// list of the node's component replaces vsrDefaultMDAs; slots it skips are "none".
func (n *sros) cvsrMDAs() ([]string, error) {
	mdas := vsrDefaultMDAs

	if c := n.kindSpecificCfg().Components; len(c) == 1 && len(c[0].MDA) > 0 {
		seen := map[int]bool{}
		highest := 0
		for _, m := range c[0].MDA {
			if m.Slot < 1 || m.Slot > vsrMaxMDAs {
				return nil, fmt.Errorf("node %q: MDA slot %d is out of range 1..%d",
					n.Cfg.ShortName, m.Slot, vsrMaxMDAs)
			}
			if seen[m.Slot] {
				return nil, fmt.Errorf("node %q: MDA slot %d is defined twice",
					n.Cfg.ShortName, m.Slot)
			}
			seen[m.Slot] = true
			highest = max(highest, m.Slot)
		}

		mdas = slices.Repeat([]string{vsrMDANone}, highest)
		for _, m := range c[0].MDA {
			mdas[m.Slot-1] = m.Type
		}
	}

	if err := checkVSRMDAs(mdas); err != nil {
		return nil, fmt.Errorf("node %q: %w", n.Cfg.ShortName, err)
	}

	return mdas, nil
}

// cvsrComponentConfig returns the card and MDA configuration of the node.
// An isa-ms-v MDA is left unprovisioned, so the user can provision the ISA type of their choice.
func (n *sros) cvsrComponentConfig() string {
	mdas, err := n.cvsrMDAs()
	if err != nil {
		return ""
	}

	card := &Component{Slot: integratedSrosCardSlot, Type: "iom-v"}
	for i, m := range mdas {
		if m != vsrMDANone && m != vsrMDAisaMS {
			card.MDA = append(card.MDA, MDA{Slot: i + 1, Type: m})
		}
	}

	return n.componentConfigFromLines(buildComponentCfgLines([]*Component{card}, ""))
}

// vsrMappedInterfaceName maps an SR OS port name (1/<mda>/<port>) to the ethN interface.
func (n *sros) vsrMappedInterfaceName(ifName string) (string, error) {
	mdas, err := n.cvsrMDAs()
	if err != nil {
		return "", err
	}

	idx, err := vsrPortToIndex(mdas, ifName)
	if err != nil {
		return "", err
	}

	return fmt.Sprintf("eth%d", idx), nil
}

// vsrCheckInterfaceNames validates the data interfaces of the node against its MDAs.
func (n *sros) vsrCheckInterfaceNames() error {
	ifaces, err := vsrDataInterfaces(n.endpointNames())
	if err != nil {
		return fmt.Errorf("node %q: %w", n.Cfg.ShortName, err)
	}

	mdas, err := n.cvsrMDAs()
	if err != nil {
		return err
	}

	if ports := vsrPorts(mdas); len(ifaces) > ports {
		return fmt.Errorf("node %q: interface eth%d is beyond the %d ports of the MDAs %q",
			n.Cfg.ShortName, len(ifaces), ports, mdas)
	}

	return nil
}

func (n *sros) endpointNames() []string {
	names := make([]string, 0, len(n.Endpoints))

	for _, ep := range n.Endpoints {
		if !ep.IsRuntimeDiscovered() {
			names = append(names, ep.GetIfaceName())
		}
	}

	return names
}

// writeVSRValues prepares values.cfg and the license in cf3.
func (n *sros) writeVSRValues(ctx context.Context) error {
	if err := n.checkCVSRMgmtAddress(); err != nil {
		return err
	}

	params, err := n.vsrValuesParams()
	if err != nil {
		return err
	}

	values, err := buildVSRValues(params)
	if err != nil {
		return fmt.Errorf("node %q: %w", n.Cfg.ShortName, err)
	}

	cf3Path := filepath.Join(n.Cfg.LabDir, configCf3)

	// the entrypoint writes bof.cfg only when it is missing, and clab owns all of its inputs
	// through values.cfg.
	bof := filepath.Join(cf3Path, vsrBofName)
	if err := os.Remove(bof); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("removing %s: %w", bof, err)
	}

	// the entrypoint copies the license only when cf3 has none, so a renewed license would
	// never reach cf3 without this copy.
	if n.Cfg.License != "" {
		dst := filepath.Join(cf3Path, vsrLicenseName)
		if err := clabutils.CopyFile(ctx, n.Cfg.License, dst,
			clabconstants.PermissionsFileDefault); err != nil {
			return fmt.Errorf("copying license %q to %q: %w", n.Cfg.License, dst, err)
		}
	}

	valuesPath := filepath.Join(n.Cfg.LabDir, vsrValuesCfgName)
	if err := clabutils.CreateFile(valuesPath, string(values)); err != nil {
		return fmt.Errorf("writing values.cfg: %w", err)
	}

	n.Cfg.Binds = append(n.Cfg.Binds,
		fmt.Sprint(valuesPath, ":", vsrValuesCfgCtrPath, ":ro"))

	log.FromContext(ctx).Debug("Generated cVSR values.cfg", "node", n.Cfg.ShortName,
		"path", valuesPath)

	return nil
}

// vsrValuesParams collects the inputs for values.cfg from the node configuration.
func (n *sros) vsrValuesParams() (vsrValuesParams, error) {
	var (
		p   vsrValuesParams
		err error
	)

	p.Hostname = n.Cfg.ShortName

	mgmt := n.Mgmt
	if mgmt == nil {
		mgmt = &clabtypes.MgmtNet{}
	}

	p.MgmtIPv4, err = vsrMgmtAddr(n.Cfg.MgmtIPv4Address, n.Cfg.MgmtIPv4PrefixLength,
		mgmt.IPv4Subnet)
	if err != nil {
		return p, fmt.Errorf("node %q: %w", n.Cfg.ShortName, err)
	}

	if n.Cfg.MgmtIPv6Address != "" {
		p.MgmtIPv6, err = vsrMgmtAddr(n.Cfg.MgmtIPv6Address, n.Cfg.MgmtIPv6PrefixLength,
			mgmt.IPv6Subnet)
		if err != nil {
			return p, fmt.Errorf("node %q: %w", n.Cfg.ShortName, err)
		}
	}

	p.MgmtGw = cmp.Or(n.Cfg.MgmtIPv4Gateway, mgmt.IPv4Gw)

	if p.DataIfaces, err = vsrDataInterfaces(n.endpointNames()); err != nil {
		return p, fmt.Errorf("node %q: %w", n.Cfg.ShortName, err)
	}

	if p.MDAs, err = n.cvsrMDAs(); err != nil {
		return p, err
	}

	// the entrypoint only applies controlCores when it knows the number of CPUs.
	cpus, err := parseCPUSet(n.Cfg.CPUSet)
	if err != nil {
		return p, fmt.Errorf("node %q: %w", n.Cfg.ShortName, err)
	}

	p.CPUs = len(cpus)

	if p.ControlCores, p.DispatcherCores, err = n.cvsrCPUTuning(false); err != nil {
		return p, fmt.Errorf("node %q: %w", n.Cfg.ShortName, err)
	}

	p.Model = n.Cfg.Env[envVSRDeploymentModel]
	if p.Model == "" {
		p.Model = vsrDefaultDeploymentModel
	}

	secret, mac := vsrDeriveIdentity(n.Cfg.LongName)

	p.Secret = n.Cfg.Env[envVSRSecret]
	if p.Secret == "" {
		p.Secret = secret
	}

	p.BaseMAC = n.Cfg.Env[envVSRBaseMAC]
	if p.BaseMAC == "" {
		p.BaseMAC = mac
	}

	if n.Cfg.DNS != nil {
		if len(n.Cfg.DNS.Servers) > 0 {
			p.DNSPrimary = n.Cfg.DNS.Servers[0]
		}

		if len(n.Cfg.DNS.Servers) > 1 {
			p.DNSSecondary = n.Cfg.DNS.Servers[1]
		}

		if len(n.Cfg.DNS.Search) > 0 {
			p.DNSDomain = n.Cfg.DNS.Search[0]
		}
	}

	return p, nil
}

// vsrMgmtAddr returns addr with its prefix length, taken from the node or the mgmt subnet.
func vsrMgmtAddr(addr string, prefixLen int, subnet string) (string, error) {
	if prefixLen == 0 {
		if _, n, err := net.ParseCIDR(subnet); err == nil {
			prefixLen, _ = n.Mask.Size()
		}
	}

	if prefixLen == 0 {
		return "", fmt.Errorf("can not determine the prefix length of the management "+
			"address %s", addr)
	}

	return fmt.Sprintf("%s/%d", addr, prefixLen), nil
}
