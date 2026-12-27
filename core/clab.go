// Copyright 2020 Nokia
// Licensed under the BSD 3-Clause License.
// SPDX-License-Identifier: BSD-3-Clause

package core

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/charmbracelet/log"
	clabcert "github.com/srl-labs/containerlab/cert"
	clabcoredependency_manager "github.com/srl-labs/containerlab/core/dependency_manager"
	claberrors "github.com/srl-labs/containerlab/errors"
	clabexec "github.com/srl-labs/containerlab/exec"
	clablabruntime "github.com/srl-labs/containerlab/labruntime"
	_ "github.com/srl-labs/containerlab/labruntime/all"
	clablinks "github.com/srl-labs/containerlab/links"
	clabnames "github.com/srl-labs/containerlab/names"
	clabnodes "github.com/srl-labs/containerlab/nodes"
	clabruntime "github.com/srl-labs/containerlab/runtime"
	_ "github.com/srl-labs/containerlab/runtime/all"
	clabruntimedocker "github.com/srl-labs/containerlab/runtime/docker"
	clabtypes "github.com/srl-labs/containerlab/types"
	clabutils "github.com/srl-labs/containerlab/utils"
	"golang.org/x/crypto/ssh"
)

var ErrNodeNotFound = errors.New("node not found")

type CLab struct {
	Config     *Config `json:"config,omitempty"`
	TopoPaths  *clabtypes.TopoPaths
	Nodes      map[string]clabnodes.Node `json:"nodes,omitempty"`
	Links      map[int]clablinks.Link    `json:"links,omitempty"`
	Endpoints  []clablinks.Endpoint
	Runtimes   map[string]clabruntime.ContainerRuntime `json:"runtimes,omitempty"`
	LabRuntime clablabruntime.LabRuntime               `json:"-"`
	// reg is a registry of node kinds
	Reg  *clabnodes.NodeRegistry
	Cert *clabcert.Cert
	// List of SSH public keys extracted from the ~/.ssh/authorized_keys file
	// and ~/.ssh/*.pub files.
	// The keys are used to enable key-based SSH access for the nodes.
	SSHPubKeys []ssh.PublicKey

	dependencyManager clabcoredependency_manager.DependencyManager
	m                 *sync.RWMutex
	mgmtRouteMu       sync.Mutex
	timeout           time.Duration
	globalRuntimeName string
	// nodeFilter is a list of node names to be deployed,
	// names are provided exactly as they are listed in the topology file.
	nodeFilter []string
	// checkBindsPaths toggle enables or disables binds paths checks
	// when set to true, bind sources are verified to exist on the host.
	checkBindsPaths bool
	// checkMgmtNetLinks toggle enables or disables the mgmt-net link checks
	// when set to true, mgmt-net links must select a defined bridge management network.
	checkMgmtNetLinks bool
	// customOwner is the user-specified owner label for the lab
	customOwner string
	// labRuntimeIdentity is the Kubernetes identity lab runtime calls act as.
	labRuntimeIdentity clablabruntime.Identity
	// managementNetworkOverridden reports whether a management network setting was
	// explicitly overridden through a ClabOption rather than read from the topology.
	managementNetworkOverridden bool
	// topologyEnv holds the env vars (key=value) the topology and the startup config
	// templates are expanded with; nil means the process environment.
	topologyEnv []string
	// topologyFileEnv holds the env vars (key=value) only the topology file is expanded with;
	// nil means topologyEnv, or the process environment.
	topologyFileEnv []string
	// gitBranch and gitHash cache Git repository information
	// to avoid repeated repository opens. Empty strings indicate not yet cached.
	gitBranch string
	gitHash   string

	renderedTopology []byte
}

// NewContainerLab function defines a new container lab.
func NewContainerLab(opts ...ClabOption) (*CLab, error) {
	c := &CLab{
		Config: &Config{
			Mgmt:     new(clabtypes.MgmtNet),
			Topology: clabtypes.NewTopology(),
		},
		TopoPaths:         &clabtypes.TopoPaths{},
		m:                 new(sync.RWMutex),
		Nodes:             make(map[string]clabnodes.Node),
		Links:             make(map[int]clablinks.Link),
		Runtimes:          make(map[string]clabruntime.ContainerRuntime),
		Cert:              &clabcert.Cert{},
		checkBindsPaths:   true,
		checkMgmtNetLinks: true,
		dependencyManager: clabcoredependency_manager.NewDependencyManager(),
	}

	c.Reg = clabnodes.NewNodeRegistry()
	c.RegisterNodes()

	for _, opt := range opts {
		err := opt(c)
		if err != nil {
			return nil, err
		}
	}

	var err error
	if c.TopoPaths.TopologyFileIsSet() {
		if c.LabRuntime != nil {
			err = c.prepareLabRuntimeTopology()
		} else {
			err = c.parseTopology()
		}
	}

	// Extract the host systems DNS servers and populate the
	// Nodes DNS Config with these if not specifically provided
	fileSystem := os.DirFS("/")
	if err := c.extractDNSServers(fileSystem); err != nil {
		return nil, err
	}

	return c, err
}

// RuntimeInitializer returns a runtime initializer function for a provided runtime name.
// Order of preference: cli flag -> env var -> default value of docker.
func RuntimeInitializer(name string) (string, clabruntime.Initializer, error) {
	name = resolveRuntimeName(name)

	runtimeInitializer, ok := clabruntime.ContainerRuntimes[name]
	if !ok {
		return name, nil, fmt.Errorf("unknown container runtime %q", name)
	}

	return name, runtimeInitializer, nil
}

func resolveRuntimeName(name string) string {
	envN := os.Getenv("CLAB_RUNTIME")
	log.Debugf("env runtime var value is %v", envN)

	switch {
	case name != "":
		return strings.ToLower(name)
	case envN != "":
		return strings.ToLower(envN)
	default:
		return clabruntimedocker.RuntimeName
	}
}

func (c *CLab) prepareLabRuntimeTopology() error {
	if c.topologyEnv != nil {
		return errors.New("topology env is not supported with lab runtimes")
	}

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

	if err := c.sanitizeLabRuntimeNames(); err != nil {
		return err
	}

	if err := c.TopoPaths.SetLabDirByPrefix(c.Config.Name); err != nil {
		return err
	}

	if c.Config.Prefix == nil {
		c.Config.Prefix = new(string)
		*c.Config.Prefix = defaultPrefix
	}

	expandedTopology, err := c.labRuntimeTopologyWithExpandedMagicVars()
	if err != nil {
		return err
	}
	c.renderedTopology = expandedTopology

	return nil
}

// sanitizeLabRuntimeNames aligns the lab and node names with what a lab runtime can name the
// objects it creates with. The lab name is renamed here so containerlab and the runtime keep
// addressing the lab by the same name; node names are renamed by the runtime itself, where the
// topology it hands over is rewritten, and are only reported here.
func (c *CLab) sanitizeLabRuntimeNames() error {
	if sanitized := clabnames.SanitizeName(c.Config.Name); sanitized != c.Config.Name {
		if sanitized == "" {
			return fmt.Errorf(
				"lab name %q holds no character a lab runtime object name can be built from",
				c.Config.Name,
			)
		}

		log.Warn(
			"Lab name cannot name the objects the lab runtime creates and was sanitized",
			"name", c.Config.Name,
			"sanitized", sanitized,
		)

		c.Config.Name = sanitized
	}

	if c.Config.Topology == nil {
		return nil
	}

	nodeNames := make([]string, 0, len(c.Config.Topology.Nodes))
	for nodeName := range c.Config.Topology.Nodes {
		nodeNames = append(nodeNames, nodeName)
	}

	renames, err := clabnames.SanitizeNodeNames(nodeNames)
	if err != nil {
		return err
	}
	if len(renames) == 0 {
		return nil
	}

	renamed := make([]string, 0, len(renames))
	for _, nodeName := range slices.Sorted(maps.Keys(renames)) {
		renamed = append(renamed, fmt.Sprintf("%s -> %s", nodeName, renames[nodeName]))
	}

	log.Warn(
		"Node names cannot name the objects the lab runtime creates and were sanitized",
		"nodes", strings.Join(renamed, ", "),
	)

	return nil
}

// ProcessTopoPath takes a topology path, which might be the path to a directory or a file
// or stdin or a URL (HTTP/HTTPS/S3) and returns the topology file name if found.
func (c *CLab) ProcessTopoPath(path string) (string, error) {
	var file string

	var err error

	switch {
	case path == "-" || path == "stdin":
		log.Debugf("interpreting topo %q as stdin", path)

		file, err = readFromStdin(c.TopoPaths.ClabTmpDir())
		if err != nil {
			return "", err
		}
	// if the path is not a local file and a URL, download the file and store it in the tmp dir
	case !clabutils.FileOrDirExists(path) &&
		clabutils.IsHttpURL(path, true):
		log.Debugf("interpreting topo %q as remote URL", path)

		file, err = downloadTopoFile(path, c.TopoPaths.ClabTmpDir())
		if err != nil {
			return "", err
		}
	// if the path is an S3 URL, download the file and store it in the tmp dir
	case clabutils.IsS3URL(path):
		log.Debugf("interpreting topo %q as S3 URL", path)

		file, err = downloadTopoFile(path, c.TopoPaths.ClabTmpDir())
		if err != nil {
			return "", err
		}

	case path == "":
		return "", fmt.Errorf("provide a path to the clab topology file")

	default:
		log.Debugf("interpreting topo %q as file path", path)

		file, err = FindTopoFileByPath(path)
		if err != nil {
			return "", err
		}
	}

	return file, nil
}

func (c *CLab) filterClabNodes(nodeFilter []string) error {
	if len(nodeFilter) == 0 {
		return nil
	}

	c.nodeFilter = nodeFilter

	if c.LabRuntime != nil {
		log.Infof("Applying node filter: %q", nodeFilter)
		return nil
	}

	// ensure that the node filter is a subset of the nodes in the topology
	for _, n := range nodeFilter {
		if _, ok := c.Config.Topology.Nodes[n]; !ok {
			return fmt.Errorf("%w: node %q is not present in the topology",
				claberrors.ErrIncorrectInput, n)
		}
	}

	log.Infof("Applying node filter: %q", nodeFilter)

	// filter nodes
	for name := range c.Config.Topology.Nodes {
		if exists := slices.Contains(nodeFilter, name); !exists {
			log.Debugf("Excluding node %s", name)
			delete(c.Config.Topology.Nodes, name)
		}
	}

	return nil
}

// initMgmtNetwork sets management network config.
func (c *CLab) initMgmtNetwork() error {
	if len(c.Config.MgmtNetworks) == 0 {
		c.Config.MgmtNetworks = clabtypes.MgmtNetworks{c.Config.Mgmt}
	} else if c.Config.MgmtNetworks[0] != c.Config.Mgmt {
		*c.Config.Mgmt = *c.Config.MgmtNetworks[0]
		c.Config.MgmtNetworks[0] = c.Config.Mgmt
	}

	log.Debugf("method initMgmtNetwork was called mgmt params %+v", c.Config.Mgmt)

	networks := make(map[string]bool, len(c.Config.MgmtNetworks))
	bridges := make(map[string]string, len(c.Config.MgmtNetworks))
	tailscaleNet := ""
	for idx, m := range c.Config.MgmtNetworks {
		if m == nil {
			return fmt.Errorf("management network entry %d is empty", idx)
		}
		if len(c.Config.MgmtNetworks) > 1 && m.Network == "" {
			return fmt.Errorf("management network entry %d requires a network name", idx)
		}
		if m.Tailscale != nil {
			if tailscaleNet != "" {
				return fmt.Errorf(
					"tailscale is set on management networks %q and %q, only one is allowed",
					tailscaleNet, m.Network,
				)
			}
			tailscaleNet = m.Network
		}

		if err := setMgmtNetworkDefaults(m, idx == 0); err != nil {
			return err
		}

		if networks[m.Network] {
			return fmt.Errorf("management network %q is defined more than once", m.Network)
		}
		networks[m.Network] = true

		if other, ok := bridges[m.Bridge]; ok && m.Bridge != "" {
			return fmt.Errorf(
				"management networks %q and %q use the same bridge %q", other, m.Network, m.Bridge,
			)
		}
		bridges[m.Bridge] = m.Network
	}

	if c.checkMgmtNetLinks {
		if err := c.validateManagementLinks(); err != nil {
			return err
		}
	}

	log.Debugf("New mgmt params are %+v", c.Config.Mgmt)

	return nil
}

func setMgmtNetworkDefaults(m *clabtypes.MgmtNet, isDefault bool) error {
	if m.Network == "" {
		m.Network = dockerNetName
	}

	// extra networks without subnets get them from the runtime's address pools,
	// node addresses within them are still assigned by the IPAM provider
	if isDefault && m.Driver != clabtypes.MgmtDriverMacvlan {
		if m.IPv4Subnet == "" && m.IPv6Subnet == "" {
			// assign the default subnets
			m.IPv4Subnet = dockerNetIPv4Addr
			m.IPv6Subnet = dockerNetIPv6Addr
		}
	}

	// by default external access is enabled if not set by a user
	if m.ExternalAccess == nil {
		m.ExternalAccess = new(bool)
		*m.ExternalAccess = true
	}

	if m.IPAM.Provider == "" {
		m.IPAM.Provider = clabtypes.IPAMProviderContainerlab
	}

	return m.Validate()
}

// mgmtNetByName returns the management network a node selected with mgmt-net.
// An empty name selects the default network.
func (c *CLab) mgmtNetByName(network string) (*clabtypes.MgmtNet, error) {
	if network == "" {
		return c.Config.Mgmt, nil
	}
	for _, m := range c.Config.MgmtNetworks {
		if m.Network == network {
			return m, nil
		}
	}
	return nil, fmt.Errorf("management network %q is not defined in the mgmt section", network)
}

// mgmtNetByNetwork returns the management network with the given runtime network name.
func (c *CLab) mgmtNetByNetwork(network string) *clabtypes.MgmtNet {
	for _, m := range c.Config.MgmtNetworks {
		if m.Network == network {
			return m
		}
	}
	return c.Config.Mgmt
}

// mgmtRuntime returns the named runtime bound to the given management network.
func (c *CLab) mgmtRuntime(
	runtimeName string,
	m *clabtypes.MgmtNet,
) (clabruntime.ContainerRuntime, error) {
	rt := c.Runtimes[runtimeName]
	if m == c.Config.Mgmt {
		return rt, nil
	}
	binder, ok := rt.(clabruntime.MgmtNetBinder)
	if !ok {
		return nil, fmt.Errorf(
			"runtime %q does not support multiple management networks", runtimeName,
		)
	}
	// network state lives in the shared *MgmtNet, so a fresh copy is equivalent
	return binder.ForMgmtNet(m), nil
}

// allMgmtNetworks returns every defined management network.
func (c *CLab) allMgmtNetworks() clabtypes.MgmtNetworks {
	if len(c.Config.MgmtNetworks) == 0 {
		return clabtypes.MgmtNetworks{c.Config.Mgmt}
	}
	return c.Config.MgmtNetworks
}

// tailscaleMgmtNet returns the management network carrying the tailscale configuration.
func (c *CLab) tailscaleMgmtNet() *clabtypes.MgmtNet {
	if c.Config == nil || c.Config.Mgmt == nil {
		return nil
	}
	for _, m := range c.allMgmtNetworks() {
		if m.Tailscale != nil {
			return m
		}
	}
	return nil
}

func (c *CLab) globalRuntime() clabruntime.ContainerRuntime {
	return c.Runtimes[c.globalRuntimeName]
}

// GetNode retrieve a node from the clab instance.
func (c *CLab) GetNode(name string) (clabnodes.Node, error) {
	if node, exists := c.Nodes[name]; exists {
		return node, nil
	}

	return nil, fmt.Errorf("%w: %s", ErrNodeNotFound, name)
}

// createNamespaceSharingDependency adds dependency between the containerlab nodes that share a
// common network namespace. When a node_a in the topology configured to be started in the netns
// of a node_b as such:
//
// node_a:
//
//	network-mode: container:node_b
//
// then node_a depends on node_b, and waits for node_b to be scheduled first.
func (c *CLab) createNamespaceSharingDependency(ctx context.Context) {
	for _, n := range c.dependencyManager.GetNodes() {
		nodeConfig := n.Config()

		netModeArr := strings.SplitN(nodeConfig.NetworkMode, ":", 2) //nolint: mnd
		if netModeArr[0] != "container" {
			// we only care about nodes with shared netns network-mode ("container:<CONTAINERNAME>")
			continue
		}

		referenceNodeName := netModeArr[1]

		referenceNode, err := c.dependencyManager.GetNode(referenceNodeName)
		if err != nil {
			log.FromContext(ctx).Warnf(
				"node %s referenced in namespace sharing not found in topology definition, "+
					"considering it an external dependency.",
				referenceNodeName,
			)

			continue
		}

		referenceNode.AddDepender(clabtypes.WaitForCreate, n, clabtypes.WaitForCreate)
	}
}

// createStaticDynamicDependency creates the dependencies between the nodes such that all nodes
// with dynamic mgmt IP are dependent on the nodes with static mgmt IP. This results in nodes with
// static mgmt IP to be scheduled before dynamic ones.
func (c *CLab) createStaticDynamicDependency() error {
	staticIPNodes := make(map[string]*clabcoredependency_manager.DependencyNode)
	dynIPNodes := make(map[string]*clabcoredependency_manager.DependencyNode)

	// divide the nodes into static and dynamic mgmt IP nodes.
	for name, n := range c.dependencyManager.GetNodes() {
		if n.Config().MgmtIPv4Address != "" || n.Config().MgmtIPv6Address != "" {
			staticIPNodes[name] = n
			continue
		}

		dynIPNodes[name] = n
	}

	// go through all the dynamic ip nodes
	for _, dynNode := range dynIPNodes {
		// and add their wait group to the static nodes, while increasing the waitgroup
		for _, staticNode := range staticIPNodes {
			err := staticNode.AddDepender(clabtypes.WaitForCreate, dynNode, clabtypes.WaitForCreate)
			if err != nil {
				return err
			}
		}
	}

	return nil
}

// createWaitForDependency adds dependencies defined in the configuration via the wait-for field
// of the deployment stages.
func (c *CLab) createWaitForDependency() error {
	for _, dependerNode := range c.dependencyManager.GetNodes() {
		// add node's waitFor nodes to the dependency manager
		for dependerStage, waitForNodes := range dependerNode.Config().Stages.GetWaitFor() {
			for _, dependee := range waitForNodes {
				dependeeNode, err := c.dependencyManager.GetNode(dependee.Node)
				if err != nil {
					return fmt.Errorf("dependee node %s not found", dependee.Node)
				}

				err = dependeeNode.AddDepender(dependerStage, dependerNode, dependee.Stage)
				if err != nil {
					return err
				}
			}
		}
	}

	return nil
}

func (c *CLab) scheduleNodeWorkerF( //nolint: funlen
	ctx context.Context,
	i int,
	input chan *clabcoredependency_manager.DependencyNode,
	wg *sync.WaitGroup,
	skipPostDeploy bool,
	execCollection *clabexec.ExecCollection,
	nodeFailCh chan<- error,
	cancelSchedule context.CancelFunc,
) {
	defer wg.Done()

	for {
		select {
		case node, ok := <-input:
			if node == nil || !ok {
				log.FromContext(ctx).Debugf("Worker %d terminating...", i)
				return
			}

			log.FromContext(ctx).Debugf("Worker %d received node: %+v", i, node.Config())

			delay := node.Config().StartupDelay
			if delay > 0 {
				log.FromContext(ctx).Infof(
					"node %q is being delayed for %d seconds",
					node.Config().ShortName,
					delay,
				)
				select {
				case <-ctx.Done():
					return
				case <-time.After(time.Duration(delay) * time.Second):
				}
			}

			if err := c.deployNode(ctx, node); err != nil {
				log.FromContext(ctx).Error(err)
				nodeFailCh <- err
				cancelSchedule()
				return
			}

			node.Done(ctx, clabtypes.WaitForCreate)

			node.EnterStage(ctx, clabtypes.WaitForCreateLinks)
			if ctx.Err() != nil {
				return
			}

			// Deploy the Nodes link endpoints
			err := node.DeployEndpoints(ctx)
			if err != nil {
				err = fmt.Errorf("node %q deploy links: %w", node.Config().ShortName, err)
				log.FromContext(ctx).Error(err)
				nodeFailCh <- err
				cancelSchedule()
				return
			}

			node.Done(ctx, clabtypes.WaitForCreateLinks)
			node.EnterStage(ctx, clabtypes.WaitForConfigure)
			if ctx.Err() != nil {
				return
			}

			if !skipPostDeploy {
				if err = c.SyncMgmtHostRoutes(ctx); err != nil {
					err = fmt.Errorf(
						"node %q post-deploy: synchronize management host routes: %w",
						node.Config().ShortName,
						err,
					)
					log.FromContext(ctx).Error(err)
					nodeFailCh <- err
					cancelSchedule()
					return
				}

				err = node.PostDeploy(ctx, &clabnodes.PostDeployParams{Nodes: c.Nodes})
				if err != nil {
					err = fmt.Errorf("node %q post-deploy: %w", node.Config().ShortName, err)
					log.FromContext(ctx).Error(err)
					nodeFailCh <- err
					cancelSchedule()
					return
				}
			}

			node.Done(ctx, clabtypes.WaitForConfigure)

			err = node.RunExecFromConfig(ctx, execCollection)
			if err != nil {
				log.FromContext(ctx).Errorf(
					"failed to run exec commands for %s: %v",
					node.GetShortName(),
					err,
				)
			}

			if node.MustWait(clabtypes.WaitForHealthy) {
				node.EnterStage(ctx, clabtypes.WaitForHealthy)
				if ctx.Err() != nil {
					return
				}
				// if there is a dependency on the healthy state of this node, enter the
				// checking procedure
				for {
					healthy, err := node.IsHealthy(ctx)
					if err != nil {
						log.FromContext(ctx).Errorf(
							"error checking for node health %v. Continuing deployment anyways",
							err,
						)

						break
					}

					if healthy {
						log.FromContext(ctx).Infof(
							"node %q turned healthy, continuing",
							node.GetShortName(),
						)
						node.Done(ctx, clabtypes.WaitForHealthy)

						break
					}

					select {
					case <-ctx.Done():
						return
					case <-time.After(time.Second):
					}
				}
			}

			if node.MustWait(clabtypes.WaitForExit) {
				node.EnterStage(ctx, clabtypes.WaitForExit)
				if ctx.Err() != nil {
					return
				}
				// if there is a dependency on the healthy state of this node, enter the
				// checking procedure
				for {
					status := node.GetContainerStatus(ctx)
					if status == clabruntime.Stopped {
						log.FromContext(ctx).Infof("node %q stopped", node.GetShortName())
						node.Done(ctx, clabtypes.WaitForExit)

						break
					}

					select {
					case <-ctx.Done():
						return
					case <-time.After(time.Second):
					}
				}
			}

		case <-ctx.Done():
			return
		}
	}
}

// skipcq: GO-R1005
func (c *CLab) scheduleNodes(
	ctx context.Context,
	maxWorkers int,
	skipPostDeploy bool,
	nodeFailCh chan<- error,
) (*sync.WaitGroup, *clabexec.ExecCollection) {
	scheduleCtx, cancelSchedule := context.WithCancel(ctx)
	concurrentChan := make(chan *clabcoredependency_manager.DependencyNode)

	execCollection := clabexec.NewExecCollection()

	numScheduledNodes := len(c.Nodes)
	if numScheduledNodes < maxWorkers {
		maxWorkers = numScheduledNodes
	}

	wg := new(sync.WaitGroup)

	// start concurrent workers
	wg.Add(maxWorkers)
	// it's safe to not check if all nodes are serial because in that case
	// maxWorkers will be 0
	for i := range maxWorkers {
		go c.scheduleNodeWorkerF(
			scheduleCtx,
			i,
			concurrentChan,
			wg,
			skipPostDeploy,
			execCollection,
			nodeFailCh,
			cancelSchedule,
		)
	}

	// Waitgroup protects the channel towards the workers of being closed too early
	workerFuncChWG := new(sync.WaitGroup)

	// schedule nodes via a go func to create links in parallel
	go func() {
		for _, dn := range c.dependencyManager.GetNodes() {
			workerFuncChWG.Add(1)
			// start a func for all the containers, then will wait for their own waitgroups
			// to be set to zero by their depending containers, then enqueue to the creation channel
			go func(node *clabcoredependency_manager.DependencyNode,
				_ clabcoredependency_manager.DependencyManager,
				workerChan chan<- *clabcoredependency_manager.DependencyNode, wfcwg *sync.WaitGroup,
			) {
				// we are entering the create stage here and not in the workerFunc
				// to avoid blocking the worker.
				// Block can happen when you have less workers than nodes
				// and nodes consume the worker but become stuck in waiting since
				// no more workers available to process other nodes that would unblock
				// the nodes stuck in waiting.
				// Entering the Create stage here would not consume a worker and let other nodes
				// to be scheduled.
				// indicate we are done, such that only when all of these functions are done,
				// the workerChan is being closed
				defer wfcwg.Done()

				node.EnterStage(scheduleCtx, clabtypes.WaitForCreate)
				// if the deploy was cancelled while waiting for the create stage, stop
				// here instead of enqueueing a node whose dependencies were never met
				// (and whose worker may already have exited).
				if scheduleCtx.Err() != nil {
					return
				}

				// wait for possible external dependencies
				err := c.waitForExternalNodeDependencies(scheduleCtx, node.Config().ShortName)
				if err != nil {
					if scheduleCtx.Err() != nil {
						return
					}
					log.FromContext(ctx).Error(err)
					nodeFailCh <- err
					cancelSchedule()
					return
				}
				// when all nodes that this node depends on are created, push it into the
				// channel; honor cancellation so the send cannot block forever once the
				// workers have unwound on Ctrl-C.
				select {
				case workerChan <- node:
				case <-scheduleCtx.Done():
				}
			}(dn, c.dependencyManager, concurrentChan, workerFuncChWG)
		}

		// Gate to make sure the channel is not closed before all the nodes made it though the
		// channel
		workerFuncChWG.Wait()
		// close the channel and thereby terminate the workerFuncs
		close(concurrentChan)
	}()

	go func() {
		wg.Wait()
		cancelSchedule()
	}()

	return wg, execCollection
}

// waitForExternalNodeDependencies makes nodes that have a reference to an external container
// network-namespace (network-mode: container:<NAME>) to wait until the referenced container is
// in started status. The wait time is 15 minutes by default.
func (c *CLab) waitForExternalNodeDependencies(ctx context.Context, nodeName string) error {
	if _, exists := c.Nodes[nodeName]; !exists {
		return fmt.Errorf("unable to find referenced node %q", nodeName)
	}

	nodeConfig := c.Nodes[nodeName].Config()

	netModeArr := strings.SplitN(nodeConfig.NetworkMode, ":", 2) //nolint: mnd
	if netModeArr[0] != "container" {
		// we only care about nodes with NetMode "container:<CONTAINERNAME>"
		return nil
	}

	// the referenced container might be an external pre-existing or a container created also by
	// the given clab topology.
	contName := netModeArr[1]

	// if the container does not exist in the list of container, it must be an external dependency
	// it can be ignored for internal processing so -> continue
	if _, exists := c.Nodes[contName]; exists {
		return nil
	}

	return clabruntime.WaitForContainerRunning(
		ctx,
		c.Runtimes[c.globalRuntimeName],
		contName,
		nodeName,
	)
}

// GetLinkNodes returns all CLab.Nodes nodes as links.Nodes enriched with the special nodes -
// host and mgmt-net. The CLab nodes are copied to a new map and thus clab.Node interface is
// converted to link.Node.
func (c *CLab) getLinkNodes() map[string]clablinks.Node {
	// resolveNodes is a map of all nodes in the topology
	// that is artificially created to combat circular dependencies.
	// If no circ deps were in place we could've used c.Nodes map instead.
	// The map is used to resolve links between the nodes by passing it in the ResolveParams struct.
	resolveNodes := make(map[string]clablinks.Node, len(c.Nodes))
	for k, v := range c.Nodes {
		resolveNodes[k] = v
	}

	// add the virtual host and mgmt-bridge nodes to the resolve nodes
	specialNodes := c.getSpecialLinkNodes()
	for _, n := range specialNodes {
		resolveNodes[n.GetShortName()] = n
	}

	return resolveNodes
}

// GetSpecialLinkNodes returns a map of special nodes that are used to resolve links.
// Special nodes are host and mgmt-bridge nodes that are not typically present in the topology file
// but are required to resolve links.
func (*CLab) getSpecialLinkNodes() map[string]clablinks.Node {
	// add the virtual host and mgmt-bridge nodes to the resolve nodes
	specialNodes := map[string]clablinks.Node{
		"host":     clablinks.GetHostLinkNode(),
		"mgmt-net": clablinks.GetMgmtBrLinkNode(),
	}

	return specialNodes
}

// ResolveLinks resolves raw links to the actual link types and stores them in the CLab.Links map.
func (c *CLab) ResolveLinks() error {
	c.resetResolvedLinks()

	resolveParams := &clablinks.ResolveParams{
		Nodes:              c.getLinkNodes(),
		DefaultMgmtNetwork: c.Config.Mgmt.Network,
		NodesFilter:        c.nodeFilter,
		LabName:            c.Config.Name,
	}

	for i, l := range c.Config.Topology.Links {
		l, err := l.Link.Resolve(resolveParams)
		if err != nil {
			return err
		}

		// if the link is nil, it means that it was filtered out
		if l == nil {
			continue
		}

		c.Endpoints = append(c.Endpoints, l.GetEndpoints()...)
		c.Links[i] = l
	}

	return nil
}

func (c *CLab) resetResolvedLinks() {
	for _, ep := range c.Endpoints {
		if ep == nil || ep.GetNode() == nil {
			continue
		}
		_ = ep.GetNode().ReleaseEndpoint(ep)
	}

	c.Endpoints = nil
	c.Links = make(map[int]clablinks.Link)
}

// extractDNSServers extracts DNS servers from the resolv.conf files
// and populates the Nodes DNS Config with these if not specifically provided.
func (c *CLab) extractDNSServers(filesys fs.FS) error {
	// extract DNS servers from the relevant resolv.conf files
	DNSServers, err := clabutils.ExtractDNSServersFromResolvConf(filesys,
		[]string{"etc/resolv.conf", "run/systemd/resolve/resolv.conf"})
	if err != nil {
		return err
	}

	// no DNS Servers found, return
	if len(DNSServers) == 0 {
		return nil
	}

	// if no dns servers are explicitly configured,
	// we set the DNS servers that we've extracted.
	for _, n := range c.Nodes {
		config := n.Config()
		// skip nodes in container network mode since docker doesn't allow
		// setting dns config for them
		if strings.HasPrefix(config.NetworkMode, "container") {
			log.Debugf(
				"Skipping DNS config for node %s as it is in container network mode",
				config.ShortName,
			)

			continue
		}

		if config.DNS == nil {
			config.DNS = &clabtypes.DNSConfig{}
		}

		if n.Config().DNS.Servers == nil {
			n.Config().DNS.Servers = DNSServers
		}
	}

	return nil
}

// CheckConnectivity checks the connectivity to all local container runtimes, returns an error if
// it encounters any, otherwise nil.
func (c *CLab) CheckConnectivity(ctx context.Context) error {
	// Lab runtimes reach their backend on the first operation and report failures there;
	// there is no local container runtime to check.
	if c.LabRuntime != nil {
		return nil
	}

	for _, r := range c.Runtimes {
		err := r.CheckConnection(ctx)
		if err != nil {
			return fmt.Errorf("could not connect to container runtime: %v", err)
		}
	}

	return nil
}
