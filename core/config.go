// Copyright 2020 Nokia
// Licensed under the BSD 3-Clause License.
// SPDX-License-Identifier: BSD-3-Clause

package core

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	gogit "github.com/go-git/go-git/v5"
	gogitplumbing "github.com/go-git/go-git/v5/plumbing"

	"github.com/charmbracelet/log"
	"github.com/pmorjan/kmod"
	clabcert "github.com/srl-labs/containerlab/cert"
	clabconstants "github.com/srl-labs/containerlab/constants"
	clablinks "github.com/srl-labs/containerlab/links"
	clabnodes "github.com/srl-labs/containerlab/nodes"
	clabruntime "github.com/srl-labs/containerlab/runtime"
	clabtypes "github.com/srl-labs/containerlab/types"
	clabutils "github.com/srl-labs/containerlab/utils"
)

const (
	// prefix is used to distinct containerlab created files/dirs/containers.
	defaultPrefix = "clab"
	// a name of a docker network that nodes management interfaces connect to.
	dockerNetName     = "clab"
	dockerNetIPv4Addr = "172.20.20.0/24"
	dockerNetIPv6Addr = "3fff:172:20:20::/64"

	// DefaultVethLinkMTU is the veth link mtu.
	DefaultVethLinkMTU = 9500

	// clab specific topology variables.
	clabDirVar     = "__clabDir__"
	clabLabNameVar = "__clabLabName__"
	nodeDirVar     = "__clabNodeDir__"
	nodeNameVar    = "__clabNodeName__"

	// clab name specific variables.
	gitBranchVar = "__gitBranch__"
	gitHashVar   = "__gitHash__"
)

// Config defines lab configuration as it is provided in the YAML file.
type Config struct {
	Name         string                 `json:"name,omitempty"`
	Prefix       *string                `json:"prefix,omitempty"`
	Mgmt         *clabtypes.MgmtNet     `json:"-" yaml:"-"`
	MgmtNetworks clabtypes.MgmtNetworks `json:"mgmt,omitempty" yaml:"mgmt,omitempty"`
	Settings     *clabtypes.Settings    `json:"settings,omitempty"`
	Topology     *clabtypes.Topology    `json:"topology,omitempty"`
	// the debug flag value as passed via cli
	// may be used by other packages to enable debug logging
	Debug bool `json:"debug"`
}

// ParseTopology parses the lab topology.
func (c *CLab) parseTopology() error {
	log.Info("Parsing & checking topology", "file", c.TopoPaths.TopologyFilenameBase())

	if strings.Contains(c.Config.Name, gitBranchVar) ||
		strings.Contains(c.Config.Name, gitHashVar) {
		r := c.magicTopoNameReplacer()
		oldName := c.Config.Name
		c.Config.Name = r.Replace(c.Config.Name)
		log.Debugf(
			"Topology name contains Git variables, substituted topology name: %q -> %q",
			oldName,
			c.Config.Name,
		)
	}

	err := c.TopoPaths.SetLabDirByPrefix(c.Config.Name)
	if err != nil {
		return err
	}

	if c.Config.Prefix == nil {
		c.Config.Prefix = new(string)
		*c.Config.Prefix = defaultPrefix
	}

	if err := c.validateKindSpecificConfigKeys(); err != nil {
		return err
	}

	// initialize Nodes and Links variable
	c.Nodes = make(map[string]clabnodes.Node)
	c.Links = make(map[int]clablinks.Link)

	// initialize the Node information from the topology map
	nodeNames := make([]string, 0, len(c.Config.Topology.Nodes))
	for nodeName := range c.Config.Topology.Nodes {
		nodeNames = append(nodeNames, nodeName)
	}

	sort.Strings(nodeNames)

	// collect node runtimes in a map[NodeName] -> RuntimeName
	nodeRuntimes := make(map[string]string)

	for nodeName, topologyNode := range c.Config.Topology.Nodes {
		// this case is when runtime was overridden at the node level
		if r := c.Config.Topology.GetNodeRuntime(nodeName); r != "" {
			log.Warn(
				"Deprecation notice",
				"notice",
				"Per-node runtime is deprecated and will be removed in a future release. "+
					"Set the lab runtime with the --runtime flag or CLAB_RUNTIME env var instead",
				"node",
				nodeName,
				"runtime",
				r,
			)

			nodeRuntimes[nodeName] = r
			continue
		}

		// this case if for non-default runtimes overriding the global default
		if topologyNode != nil {
			if r, ok := clabnodes.NonDefaultRuntimes[topologyNode.Kind]; ok {
				nodeRuntimes[nodeName] = r
				continue
			}
		}

		// saving the global default runtime
		nodeRuntimes[nodeName] = c.globalRuntimeName
	}

	// initialize any extra runtimes
	for _, r := range nodeRuntimes {
		// Nodes of a lab runtime are only described here; they are not run by a local
		// container runtime.
		if c.LabRuntime != nil {
			break
		}

		// this is the case for already init'ed runtimes
		if _, ok := c.Runtimes[r]; ok {
			continue
		}

		if rInit, ok := clabruntime.ContainerRuntimes[r]; ok {
			newRuntime := rInit()
			defaultConfig := c.Runtimes[c.globalRuntimeName].Config()

			err := newRuntime.Init(
				clabruntime.WithConfig(&defaultConfig),
			)
			if err != nil {
				return fmt.Errorf("failed to init the container runtime: %s", err)
			}

			c.Runtimes[r] = newRuntime
		}
	}

	for idx, nodeName := range nodeNames {
		err = c.NewNode(nodeName, nodeRuntimes[nodeName], c.Config.Topology.Nodes[nodeName], idx)
		if err != nil {
			return err
		}
	}

	// bridges in the namespace of a container reach the container through the topology nodes
	for _, node := range c.Nodes {
		if n, ok := node.(interface {
			SetTopologyNodes(map[string]clabnodes.Node)
		}); ok {
			n.SetTopologyNodes(c.Nodes)
		}
	}

	return c.injectTailscaleSidecars()
}

// LoadTopologyNodes builds the topology's nodes and links for a lab runtime, without a
// container runtime behind them. Lab runtimes skip this when they parse a topology; commands
// that render the topology file itself, such as graph, need the nodes. With a local runtime the
// nodes are already built, and it does nothing.
func (c *CLab) LoadTopologyNodes() error {
	if c.LabRuntime == nil || !c.TopoPaths.TopologyFileIsSet() {
		return nil
	}

	return c.parseTopology()
}

// NewNode initializes a new node object.
func (c *CLab) NewNode(
	nodeName,
	nodeRuntime string,
	nodeDef *clabtypes.NodeDefinition,
	idx int,
) error {
	nodeCfg, err := c.createNodeCfg(nodeName, nodeDef, idx)
	if err != nil {
		return err
	}

	if err := c.initNode(nodeCfg, nodeRuntime); err != nil {
		return err
	}

	cfg := c.Nodes[nodeName].Config()
	if len(c.Config.MgmtNetworks) > 1 && cfg.MgmtNet == "" && cfg.ManagementIPAMEligible() {
		return fmt.Errorf(
			"node %q must set mgmt-net when several management networks are defined",
			nodeName,
		)
	}

	return nil
}

func (c *CLab) initNode(nodeCfg *clabtypes.NodeConfig, nodeRuntime string) error {
	// construct node
	n, err := c.Reg.NewNodeOfKind(nodeCfg.Kind)
	if err != nil {
		return fmt.Errorf("constructing node %q: %w", nodeCfg.ShortName, err)
	}

	// adding default labels to the node config
	// so that the labels are present in the node config
	// and can be copied to the child components
	// at the time of the node init
	c.addDefaultLabels(nodeCfg)
	labelsToEnvVars(nodeCfg)

	// nodes on a non-default management network get a runtime bound to that network
	rt := c.Runtimes[nodeRuntime]
	mgmtNet := c.mgmtNetByNetwork(nodeCfg.MgmtNet)
	if mgmtNet != c.Config.Mgmt && rt != nil {
		if rt, err = c.mgmtRuntime(nodeRuntime, mgmtNet); err != nil {
			return fmt.Errorf("node %q: %w", nodeCfg.ShortName, err)
		}
	}

	// Init
	err = n.Init(nodeCfg, clabnodes.WithRuntime(rt), clabnodes.WithMgmtNet(mgmtNet))
	if err != nil {
		log.Errorf("failed to initialize node %q: %v", nodeCfg.ShortName, err)

		return fmt.Errorf("failed to initialize node %q: %v", nodeCfg.ShortName, err)
	}

	c.Nodes[nodeCfg.ShortName] = n
	// adding default labels 2nd time in case node init
	// overwrote original values for the default labels
	c.addDefaultLabels(n.Config())
	labelsToEnvVars(n.Config())

	return nil
}

// AddPlaceholderNode adds a node whose underlying resource already exists outside this lab.
func (c *CLab) AddPlaceholderNode(nodeCfg *clabtypes.NodeConfig) error {
	if nodeCfg == nil || nodeCfg.ShortName == "" || nodeCfg.Kind == "" {
		return errors.New("placeholder node requires a name and kind")
	}
	if _, exists := c.Nodes[nodeCfg.ShortName]; exists {
		return fmt.Errorf("node %q already exists", nodeCfg.ShortName)
	}
	rt, exists := c.Runtimes[nodeCfg.Runtime]
	if !exists {
		return fmt.Errorf("runtime %q not found for node %q", nodeCfg.Runtime, nodeCfg.ShortName)
	}
	n, err := c.Reg.NewNodeOfKind(nodeCfg.Kind)
	if err != nil {
		return fmt.Errorf("constructing node %q: %w", nodeCfg.ShortName, err)
	}
	if err := n.Init(
		nodeCfg,
		clabnodes.WithRuntime(rt),
		clabnodes.WithMgmtNet(c.Config.Mgmt),
	); err != nil {
		return fmt.Errorf("initializing node %q: %w", nodeCfg.ShortName, err)
	}

	if c.Nodes == nil {
		c.Nodes = make(map[string]clabnodes.Node)
	}
	c.Nodes[nodeCfg.ShortName] = n

	return nil
}

func (c *CLab) privilegedByDefault(kind string) bool {
	if c.Reg != nil {
		if regEntry := c.Reg.Kind(kind); regEntry != nil {
			return regEntry.PrivilegedByDefault()
		}
	}

	return true
}

func (c *CLab) nodeLongName(nodeName string) string {
	switch *c.Config.Prefix {
	case "":
		return nodeName
	case "__lab-name":
		return fmt.Sprintf("%s-%s", c.Config.Name, nodeName)
	default:
		return fmt.Sprintf("%s-%s-%s", *c.Config.Prefix, c.Config.Name, nodeName)
	}
}

func (c *CLab) resolvePidMode(pidMode string) string {
	target, isContainerMode := strings.CutPrefix(pidMode, "container:")
	if !isContainerMode || target == "" {
		return pidMode
	}
	if _, isTopologyNode := c.Config.Topology.Nodes[target]; !isTopologyNode {
		return pidMode
	}

	return "container:" + c.nodeLongName(target)
}

func (c *CLab) createNodeCfg( //nolint: funlen
	nodeName string,
	nodeDef *clabtypes.NodeDefinition,
	idx int,
) (*clabtypes.NodeConfig, error) {
	kind := strings.ToLower(c.Config.Topology.GetNodeKind(nodeName))
	privileged := c.Config.Topology.GetNodePrivileged(nodeName, c.privilegedByDefault(kind))

	longName := c.nodeLongName(nodeName)

	nodeCfg := &clabtypes.NodeConfig{
		ShortName:       nodeName, // just the node name as seen in the topo file
		LongName:        longName, // by default clab-$labName-$nodeName
		Hostname:        c.Config.Topology.GetNodeHostname(nodeName),
		Fqdn:            strings.Join([]string{nodeName, c.Config.Name, "io"}, "."),
		LabDir:          c.TopoPaths.NodeDir(nodeName),
		Index:           idx,
		Group:           c.Config.Topology.GetNodeGroup(nodeName),
		Kind:            kind,
		NodeType:        c.Config.Topology.GetNodeType(nodeName),
		Position:        c.Config.Topology.GetNodePosition(nodeName),
		Image:           c.Config.Topology.GetNodeImage(nodeName),
		ImagePullPolicy: c.Config.Topology.GetNodeImagePullPolicy(nodeName),
		User:            c.Config.Topology.GetNodeUser(nodeName),
		Entrypoint:      c.Config.Topology.GetNodeEntrypoint(nodeName),
		Cmd:             c.Config.Topology.GetNodeCmd(nodeName),
		Exec:            c.Config.Topology.GetNodeExec(nodeName),
		Env:             c.Config.Topology.GetNodeEnv(nodeName),
		TopologyEnv:     c.topologyEnv,
		NetworkMode:     c.Config.Topology.GetNodeNetworkMode(nodeName),
		Sysctls:         c.Config.Topology.GetSysCtl(nodeName),
		Runtime:         c.Config.Topology.GetNodeRuntime(nodeName),
		Devices:         c.Config.Topology.GetNodeDevices(nodeName),
		CapAdd:          c.Config.Topology.GetNodeCapAdd(nodeName),
		Privileged:      privileged,
		CgroupnsMode:    c.Config.Topology.GetNodeCgroupnsMode(nodeName),
		CgroupParent:    c.Config.Topology.GetNodeCgroupParent(nodeName),
		PidMode:         c.resolvePidMode(c.Config.Topology.GetNodePidMode(nodeName)),
		Tmpfs:           c.Config.Topology.GetNodeTmpfs(nodeName),
		SecurityOpts:    c.Config.Topology.GetNodeSecurityOpts(nodeName),
		ShmSize:         c.Config.Topology.GetNodeShmSize(nodeName),
		CPU:             c.Config.Topology.GetNodeCPU(nodeName),
		CPUSet:          c.Config.Topology.GetNodeCPUSet(nodeName),
		Memory:          c.Config.Topology.GetNodeMemory(nodeName),
		StartupDelay:    c.Config.Topology.GetNodeStartupDelay(nodeName),
		AutoRemove:      c.Config.Topology.GetNodeAutoRemove(nodeName),
		RestartPolicy:   c.Config.Topology.GetRestartPolicy(nodeName),
		LinkApplyMode:   c.Config.Topology.GetNodeLinkApplyMode(nodeName),
		DNS:             c.Config.Topology.GetNodeDns(nodeName),
		Certificate:     c.Config.Topology.GetCertificateConfig(nodeName),
		Healthcheck:     c.Config.Topology.GetHealthCheckConfig(nodeName),
		Aliases:         c.Config.Topology.GetNodeAliases(nodeName),
	}

	if nodeCfg.Certificate != nil &&
		!clabcert.IsValidKeyAlgorithm(nodeCfg.Certificate.KeyAlgorithm) {
		return nil, fmt.Errorf(
			"node %q has invalid certificate key-algorithm %q, supported algorithms: %s, %s",
			nodeName,
			nodeCfg.Certificate.KeyAlgorithm,
			clabcert.KeyAlgorithmRSA,
			clabcert.KeyAlgorithmECDSA,
		)
	}

	if nodeCfg.Certificate != nil && !clabcert.IsValidKeySize(
		nodeCfg.Certificate.KeyAlgorithm, nodeCfg.Certificate.KeySize,
	) {
		return nil, fmt.Errorf(
			"node %q has invalid certificate key-size %d for key-algorithm %q, supported ECDSA key sizes: 256, 384, 521",
			nodeName,
			nodeCfg.Certificate.KeySize,
			nodeCfg.Certificate.KeyAlgorithm,
		)
	}

	if nodeCfg.LinkApplyMode != "" && !nodeCfg.LinkApplyMode.IsValid() {
		return nil, fmt.Errorf(
			"node %q has invalid link-apply-mode %q, valid values: %s, %s, %s",
			nodeName,
			nodeCfg.LinkApplyMode,
			clabnodes.LinkApplyModeLive,
			clabnodes.LinkApplyModeRestart,
			clabnodes.LinkApplyModeRecreate,
		)
	}

	// Resolve credentials: topology settings take priority, falling back to kind's hardcoded
	// defaults from the node registry.
	nodeCfg.Credentials.Username = c.Config.Topology.GetNodeUsername(nodeName)
	nodeCfg.Credentials.Password = c.Config.Topology.GetNodePassword(nodeName)
	// Resolve the SSH identity-file path against the topology directory (and expand ~) so the
	// rendered ssh_config works regardless of the cwd ssh is later invoked from.
	if identityFile := c.Config.Topology.GetNodeIdentityFile(nodeName); identityFile != "" {
		nodeCfg.Credentials.IdentityFile = clabutils.ResolvePath(
			identityFile,
			c.TopoPaths.TopologyFileDir(),
		)
	}

	if nodeCfg.Credentials.Username == "" || nodeCfg.Credentials.Password == "" {
		if regEntry := c.Reg.Kind(kind); regEntry != nil {
			creds := regEntry.GetCredentials()
			if nodeCfg.Credentials.Username == "" {
				nodeCfg.Credentials.Username = creds.GetUsername()
			}
			if nodeCfg.Credentials.Password == "" {
				nodeCfg.Credentials.Password = creds.GetPassword()
			}
		}
	}

	if nodeDef != nil {
		nodeCfg.MgmtIPv4Address = nodeDef.MgmtIPv4
		nodeCfg.MgmtIPv6Address = nodeDef.MgmtIPv6
	}

	mgmtNetName := c.Config.Topology.GetNodeMgmtNet(nodeName)
	mgmtNet, err := c.mgmtNetByName(mgmtNetName)
	if err != nil {
		return nil, fmt.Errorf("node %q: %w", nodeName, err)
	}
	// with several management networks the node must select one, enforced in NewNode
	if nodeCfg.NetworkMode != "host" && nodeCfg.NetworkMode != "none" &&
		!strings.HasPrefix(nodeCfg.NetworkMode, "container:") &&
		(mgmtNetName != "" || len(c.Config.MgmtNetworks) < 2) {
		nodeCfg.MgmtNet = mgmtNet.Network
	}

	nodeCfg.KindSpecificConfig, err = c.decodeKindSpecificConfig(c.Config.Topology, nodeName, kind)
	if err != nil {
		return nil, err
	}

	nodeCfg.Stages, err = c.Config.Topology.GetStages(nodeName)
	if err != nil {
		return nil, err
	}

	// load environment variables
	err = addEnvVarsToNodeCfg(c, nodeCfg)
	if err != nil {
		return nil, err
	}

	log.Debugf("node config: %+v", nodeCfg)

	// process startup-config
	err = c.processStartupConfig(nodeCfg)
	if err != nil {
		return nil, err
	}

	nodeCfg.EnforceStartupConfig = c.Config.Topology.GetNodeEnforceStartupConfig(
		nodeCfg.ShortName,
	)
	nodeCfg.SuppressStartupConfig = c.Config.Topology.GetNodeSuppressStartupConfig(
		nodeCfg.ShortName,
	)

	err = c.processNodeLicense(nodeCfg)
	if err != nil {
		return nil, err
	}

	// initialize bind mounts
	binds, err := c.Config.Topology.GetNodeBinds(nodeName)
	if err != nil {
		return nil, err
	}

	err = c.resolveBindPaths(binds, nodeName)
	if err != nil {
		return nil, err
	}

	nodeCfg.Binds = binds

	// initialize volumes
	volumes, err := c.Config.Topology.GetNodeVolumes(nodeName)
	if err != nil {
		return nil, err
	}
	err = c.resolveVolumePaths(volumes, nodeName)
	if err != nil {
		return nil, err
	}
	nodeCfg.Volumes = volumes

	nodeCfg.PortSet, nodeCfg.PortBindings, nodeCfg.TailscalePorts, err =
		c.Config.Topology.GetNodePortMappings(nodeName)
	if err != nil {
		return nil, err
	}

	nodeCfg.Labels = c.Config.Topology.GetNodeLabels(nodeCfg.ShortName)

	nodeCfg.Config = c.Config.Topology.GetNodeConfigDispatcher(nodeCfg.ShortName)

	c.processNodeExecs(nodeCfg)

	return nodeCfg, nil
}

// processStartupConfig processes the raw path of the startup-config as it is defined in the
// topology file. It handles remote files, local files and embedded configs.
// As a result the `nodeCfg.StartupConfig` will be set to an absPath of the startup config file.
func (c *CLab) processStartupConfig(nodeCfg *clabtypes.NodeConfig) error {
	// replace __clabNodeName__ magic var in startup-config path with node short name
	r := c.magicVarReplacer(nodeCfg.ShortName)
	p := r.Replace(c.Config.Topology.GetNodeStartupConfig(nodeCfg.ShortName))

	var err error
	p, err = clabutils.ProcessDownloadableAndEmbeddedFile(
		context.Background(),
		nodeCfg.ShortName,
		p,
		"embedded.partial.cfg",
		c.TopoPaths,
	)
	if err != nil {
		return err
	}

	// resolve the startup config path to an abs path
	nodeCfg.StartupConfig = clabutils.ResolvePath(p, c.TopoPaths.TopologyFileDir())

	return nil
}

// processNodeLicense materializes the license file reference from the topology file.
func (c *CLab) processNodeLicense(nodeCfg *clabtypes.NodeConfig) error {
	p := c.Config.Topology.GetNodeLicense(nodeCfg.ShortName)
	if p == "" {
		return nil
	}

	var err error
	p, err = clabutils.ProcessDownloadableAndEmbeddedFile(
		context.Background(),
		nodeCfg.ShortName,
		p,
		"embedded.lic",
		c.TopoPaths,
	)
	if err != nil {
		return err
	}

	nodeCfg.License = clabutils.ResolvePath(p, c.TopoPaths.TopologyFileDir())

	return nil
}

// checkTopologyDefinition runs topology checks and returns any errors found.
// This function runs after topology file is parsed and all nodes/links are initialized.
func (c *CLab) checkTopologyDefinition(ctx context.Context) error {
	if err := c.verifyLinks(ctx, c.globalRuntime().Config().VerifyLinkParams); err != nil {
		return err
	}

	if err := c.verifyRootNetNSLinks(); err != nil {
		return err
	}

	// Check deployment conditions for all nodes (sequentially)
	for _, node := range c.Nodes {
		err := node.CheckDeploymentConditions(ctx)
		if err != nil {
			return err
		}
	}

	if err := c.verifyDuplicateAddresses(); err != nil {
		return err
	}

	if err := c.verifyTailscaleProxy(ctx); err != nil {
		return err
	}

	if err := c.verifyContainersUniqueness(ctx); err != nil {
		return err
	}

	// Pull images for all nodes concurrently
	return c.pullImagesForNodes(ctx)
}

// verifyRootNetNSLinks makes sure, that there will be no overlap in
// interface names for Root Network Namespace bases nodes.
func (c *CLab) verifyRootNetNSLinks() error {
	rootEpNames := map[string]string{}

	// iterate through nodes
	for _, n := range c.Nodes {
		// check if they are RootNamespace based
		if n.Config().IsRootNamespaceBased {
			// if so, add their ep names to the list of rootEpNames
			for _, e := range n.GetEndpoints() {
				if val, exists := rootEpNames[e.GetIfaceName()]; exists {
					return fmt.Errorf(
						"root network namespace endpoint %q defined by multiple nodes [%s, %s]",
						e.GetIfaceName(), val, e.GetNode().GetShortName(),
					)
				}

				rootEpNames[e.GetIfaceName()] = e.GetNode().GetShortName()
			}
		}
	}

	// we also need to take the two special nodes host and mgmt-br into account
	for _, n := range append(
		[]clablinks.Node{clablinks.GetHostLinkNode()},
		clablinks.GetMgmtBrLinkNodes()...,
	) {
		// if so, add their ep names to the list of rootEpNames
		for _, e := range n.GetEndpoints() {
			if val, exists := rootEpNames[e.GetIfaceName()]; exists {
				return fmt.Errorf(
					"root network namespace endpoint %q defined by multiple nodes [%s, %s]",
					e.GetIfaceName(), val, e.GetNode().GetShortName(),
				)
			}

			rootEpNames[e.GetIfaceName()] = e.GetNode().GetShortName()
		}
	}

	return nil
}

// verifyLinks checks if all the endpoints in the links section of the topology file
// appear only once.
func (c *CLab) verifyLinks(
	ctx context.Context,
	params *clablinks.VerifyLinkParams,
) error {
	var err error

	var verificationErrors []error

	for _, e := range c.Endpoints {
		err = e.Verify(ctx, params)
		if err != nil {
			verificationErrors = append(verificationErrors, err)
		}
	}

	if len(verificationErrors) > 0 {
		return errors.Join(verificationErrors...)
	}

	return nil
}

// LoadKernelModules loads containerlab-required kernel modules.
func (*CLab) loadKernelModules(ctx context.Context) error {
	modules := []string{"ip_tables", "ip6_tables"}

	opts := []kmod.Option{
		kmod.SetInitFunc(clabutils.ModInitFunc),
	}

	for _, m := range modules {
		isLoaded, err := clabutils.IsKernelModuleLoaded(m)
		if err != nil {
			return err
		}

		if isLoaded {
			log.FromContext(ctx).Debugf("kernel module %q is already loaded", m)

			continue
		}

		log.FromContext(ctx).Debugf("kernel module %q is not loaded. Trying to load", m)
		// trying to load the kernel modules.
		km, err := kmod.New(opts...)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				log.FromContext(ctx).Debugf(
					"No loadable kernel module support (%v). Assuming module %q is built into the kernel",
					err,
					m,
				)

				return nil
			}

			log.FromContext(ctx).Warnf("Unable to init module loader: %v. Skipping...", err)

			return nil
		}

		err = km.Load(m, "", 0)
		if err != nil {
			return fmt.Errorf(
				"kernel module %q is not loaded, not built-in and could not be loaded: %w", m, err,
			)
		}

		log.FromContext(ctx).Debugf("kernel module %q loaded successfully", m)
	}

	return nil
}

// verifyDuplicateAddresses checks that every static IP address in the topology is unique.
func (c *CLab) verifyDuplicateAddresses() error {
	dupIps := map[string]struct{}{}
	for _, node := range c.Nodes {
		ips := []string{node.Config().MgmtIPv4Address, node.Config().MgmtIPv6Address}
		if ips[0] == "" && ips[1] == "" {
			continue
		}

		for _, ip := range ips {
			if _, exists := dupIps[ip]; !exists {
				if ip == "" {
					continue
				}

				dupIps[ip] = struct{}{}
			} else {
				return fmt.Errorf(
					"management IP address %s appeared more than once in the topology file",
					ip,
				)
			}
		}
	}

	return nil
}

// verifyContainersUniqueness ensures that nodes defined in the topology do not have names of the
// existing containers additionally it checks that the lab name is unique and no containers are
// currently running with the same lab name label.
func (c *CLab) verifyContainersUniqueness(ctx context.Context) error {
	nctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()

	containers, err := c.ListContainers(nctx)
	if err != nil {
		return err
	}

	if len(containers) == 0 {
		return nil
	}

	var dups []string

	for idx := range c.Nodes {
		if c.Nodes[idx].Config().SkipUniquenessCheck {
			continue
		}

		for cIdx := range containers {
			if c.Nodes[idx].Config().LongName == containers[cIdx].Names[0] {
				dups = append(dups, c.Nodes[idx].Config().LongName)
			}
		}
	}

	if len(dups) != 0 {
		return fmt.Errorf(
			"containers %q already exist. Add '--reconfigure' flag to the deploy command to "+
				"first remove the containers and then deploy the lab",
			dups,
		)
	}

	// check that none of the existing containers has a label that matches
	// the lab name of a currently deploying lab
	// this ensures lab uniqueness
	for idx := range containers {
		if containers[idx].Labels[clabconstants.Containerlab] == c.Config.Name {
			return fmt.Errorf(
				"the '%s' lab has already been deployed. Destroy the lab before deploying a "+
					"lab with the same name", c.Config.Name,
			)
		}
	}

	return nil
}

// resolveBindPaths resolves the host paths in a bind string, such as
// /hostpath:/remotepath(:options) string it allows host path to have `~` and relative path to an
// absolute path the list of binds will be changed in place. if the host path doesn't exist, the
// error will be returned.
func (c *CLab) resolveBindPaths(binds []string, nodeName string) error {
	// checks are skipped when, for example, the destroy operation is run
	if !c.checkBindsPaths {
		return nil
	}

	for i := range binds {
		// host path is a first element in a /hostpath:/remotepath(:options) string
		elems := strings.Split(binds[i], ":")

		// replace special variables
		r := c.magicVarReplacer(nodeName)
		hp := r.Replace(elems[0])
		hp = clabutils.ResolvePath(hp, c.TopoPaths.TopologyFileDir())

		caDir := c.TopoPaths.CABaseDir()
		_, err := os.Stat(hp)
		if err != nil {
			// check if the hostpath mount has a reference to ansible-inventory.yml or
			// topology-data.json or the generated CA directory. These paths are created by
			// containerlab upon lab deployment.
			if hp != c.TopoPaths.AnsibleInventoryFileAbsPath() &&
				hp != c.TopoPaths.TopoExportFile() &&
				filepath.Clean(hp) != caDir {
				return fmt.Errorf("failed to verify bind path: %v", err)
			}
		}

		elems[0] = hp
		binds[i] = strings.Join(elems, ":")
	}

	return nil
}

func (c *CLab) resolveVolumePaths(volumes []string, nodeName string) error {
	// checks are skipped when, for example, the destroy operation is run
	if !c.checkBindsPaths {
		return nil
	}

	for i := range volumes {
		elems := strings.Split(volumes[i], ":")

		if len(elems) == 1 {
			// anonymous volume target only
			continue
		}

		if len(elems) > 1 {
			// replace special variables in the volume source
			r := c.magicVarReplacer(nodeName)
			new_vol := r.Replace(elems[0])
			elems[0] = new_vol
			volumes[i] = strings.Join(elems, ":")
		}
	}

	return nil
}

// HasKind returns true if kind k is found in the list of nodes.
func (c *CLab) HasKind(k string) bool {
	for _, n := range c.Nodes {
		if n.Config().Kind == k {
			log.Warn("found")
			return true
		}
	}

	return false
}

func (c *CLab) addDefaultLabels(cfg *clabtypes.NodeConfig) {
	if cfg.Labels == nil {
		cfg.Labels = map[string]string{}
	}

	cfg.Labels[clabconstants.Containerlab] = c.Config.Name
	cfg.Labels[clabconstants.NodeName] = cfg.ShortName
	cfg.Labels[clabconstants.LongName] = cfg.LongName
	cfg.Labels[clabconstants.NodeKind] = cfg.Kind
	cfg.Labels[clabconstants.NodeType] = cfg.NodeType
	cfg.Labels[clabconstants.NodeGroup] = cfg.Group
	cfg.Labels[clabconstants.NodeLabDir] = cfg.LabDir
	cfg.Labels[clabconstants.TopoFile] = c.TopoPaths.TopologyFilenameAbsPath()

	cfg.Labels[clabconstants.Owner] = c.labOwner()

	gitBranch, gitHash := c.getGitInfo()

	if gitBranch != "none" {
		cfg.Labels[clabconstants.GitBranch] = gitBranch
		if gitHash != "none" {
			cfg.Labels[clabconstants.GitHash] = gitHash
		}
	}
}

func (c *CLab) labOwner() string {
	if c.customOwner != "" {
		return c.customOwner
	}

	if owner := os.Getenv("SUDO_USER"); owner != "" {
		return owner
	}

	return os.Getenv("USER")
}

// labelsToEnvVars adds labels to env vars with CLAB_LABEL_ prefix added
// and labels value sanitized.
func labelsToEnvVars(n *clabtypes.NodeConfig) {
	if n.Env == nil {
		n.Env = map[string]string{}
	}

	for k, v := range n.Labels {
		// add the value to the node env with a prefixed and special chars cleaned up key
		n.Env["CLAB_LABEL_"+clabutils.ToEnvKey(k)] = v
	}
}

// addEnvVarsToNodeCfg adds env vars that come from different sources to node config struct.
func addEnvVarsToNodeCfg(c *CLab, nodeCfg *clabtypes.NodeConfig) error {
	// Load content of the EnvVarFiles
	envFileContent, err := clabutils.LoadEnvVarFiles(c.TopoPaths.TopologyFileDir(),
		c.Config.Topology.GetNodeEnvFiles(nodeCfg.ShortName))
	if err != nil {
		return err
	}
	// Merge EnvVarFiles content and the existing env variable
	nodeCfg.Env = clabutils.MergeStringMaps(envFileContent, nodeCfg.Env)

	// Default set of no_proxy entries
	noProxyDefaults := []string{"localhost", "127.0.0.1", "::1", "*.local"}

	// check if either of the no_proxy variables exists
	noProxyLower, existsLower := nodeCfg.Env["no_proxy"]
	noProxyUpper, existsUpper := nodeCfg.Env["NO_PROXY"]

	var noProxy string

	switch {
	case existsLower:
		noProxy = noProxyLower
	case existsUpper:
		noProxy = noProxyUpper
	default:
		noProxy = strings.Join(noProxyDefaults, ",")
	}

	if existsLower || existsUpper {
		for _, defaultValue := range noProxyDefaults {
			if !strings.Contains(noProxy, defaultValue) {
				noProxy = noProxy + "," + defaultValue
			}
		}
	}

	// add all clab nodes to the no_proxy variable, if they have a static IP assigned,
	// add this as well
	var noProxyList []string //nolint:prealloc
	for key := range c.Config.Topology.Nodes {
		noProxyList = append(noProxyList, key)

		nodeConfig := c.Config.Topology.Nodes[key]
		if nodeConfig == nil {
			continue
		}

		if nodeConfig.MgmtIPv4 != "" {
			noProxyList = append(noProxyList, nodeConfig.MgmtIPv4)
		}

		if nodeConfig.MgmtIPv6 != "" {
			noProxyList = append(noProxyList, nodeConfig.MgmtIPv6)
		}
	}

	// add mgmt subnet range for the sake of completeness - some OS support it, others don't
	if c.Config.Mgmt.IPv4Subnet != "" {
		noProxyList = append(noProxyList, c.Config.Mgmt.IPv4Subnet)
	}

	if c.Config.Mgmt.IPv6Subnet != "" {
		noProxyList = append(noProxyList, c.Config.Mgmt.IPv6Subnet)
	}

	// sort for better readability
	sort.Strings(noProxyList)

	noProxy = noProxy + "," + strings.Join(noProxyList, ",")

	nodeCfg.Env["no_proxy"] = noProxy
	nodeCfg.Env["NO_PROXY"] = noProxy

	return nil
}

// processNodeExecs replaces magic variables in node and stage execs.
func (c *CLab) processNodeExecs(nodeCfg *clabtypes.NodeConfig) {
	r := c.magicVarReplacer(nodeCfg.ShortName)

	for i, e := range nodeCfg.Exec {
		nodeCfg.Exec[i] = r.Replace(e)
	}

	if nodeCfg.Stages == nil {
		return
	}

	stages := []*clabtypes.StageBase{
		&nodeCfg.Stages.Create.StageBase,
		&nodeCfg.Stages.CreateLinks.StageBase,
		&nodeCfg.Stages.Configure.StageBase,
		&nodeCfg.Stages.Healthy.StageBase,
		&nodeCfg.Stages.Exit.StageBase,
	}

	for _, stage := range stages {
		for i, exec := range stage.Execs {
			execCopy := *exec
			execCopy.Command = r.Replace(exec.Command)
			stage.Execs[i] = &execCopy
		}
	}
}

// magicVarReplacer returns a string replacer that replaces all supported magic variables.
func (c *CLab) magicVarReplacer(nodeName string) *strings.Replacer {
	labLongName := filepath.Base(c.TopoPaths.TopologyLabDir())

	replacerPairs := []string{
		clabDirVar, c.TopoPaths.TopologyLabDir(),
		clabLabNameVar, labLongName,
	}

	if nodeName != "" {
		replacerPairs = append(replacerPairs,
			nodeDirVar, c.TopoPaths.NodeDir(nodeName),
			nodeNameVar, nodeName,
		)
	}

	return strings.NewReplacer(replacerPairs...)
}

// magicTopoNameReplacer returns a string replacer that replaces all git branch variables in the
// topology name.
func (c *CLab) magicTopoNameReplacer() *strings.Replacer {
	gitBranch, gitHash := c.getGitInfo()

	if gitHash == "none" && gitBranch == "none" {
		log.Warnf(
			"topology name uses git variables, but no Git repository found at %q - variables will be replaced with 'none'",
			c.TopoPaths.TopologyFileDir(),
		)
	}

	// Replace illegal characters in branch name
	gitBranch = strings.ReplaceAll(gitBranch, "/", "-")

	log.Debugf("Git repo variables will be the following: branch: %q hash: %q", gitBranch, gitHash)

	return strings.NewReplacer(
		gitBranchVar, gitBranch,
		gitHashVar, gitHash,
	)
}

func (c *CLab) getGitInfo() (string, string) {
	// Return cached values if available (non-empty gitBranch indicates cached)
	if c.gitBranch != "" {
		// If hash wasn't set, return "none" for hash
		if c.gitHash == "" {
			return c.gitBranch, "none"
		}
		return c.gitBranch, c.gitHash
	}

	// Initialize defaults
	gitBranch := "none"
	gitHash := "none"

	repo, err := gogit.PlainOpen(c.TopoPaths.TopologyFileDir())
	if err != nil {
		// Not a git repository - cache and return defaults
		c.gitBranch = gitBranch
		c.gitHash = gitHash
		return gitBranch, gitHash
	}

	repoHead, err := repo.Head()
	if err != nil {
		// Try symbolic head
		symbolicHead, err := repo.Storer.Reference(gogitplumbing.HEAD)
		if err != nil || symbolicHead.Type() != gogitplumbing.SymbolicReference {
			log.Debugf("Could not determine Git branch/hash: %v", err)
			// Cache the defaults
			c.gitBranch = gitBranch
			c.gitHash = gitHash
			return gitBranch, gitHash
		}
		gitBranch = strings.TrimPrefix(symbolicHead.Target().String(), "refs/heads/")
		// For symbolic refs, we might not have a hash readily available
		gitHash = "none"
	} else {
		gitBranch = repoHead.Name().Short()
		// Use short hash (7 characters) instead of full 40-character hash
		gitHash = repoHead.Hash().String()[:7]
	}

	// Cache the results
	c.gitBranch = gitBranch
	c.gitHash = gitHash

	return gitBranch, gitHash
}
