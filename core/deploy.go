package core

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/srl-labs/containerlab/mgmt"
	clabtypes "github.com/srl-labs/containerlab/types"

	"github.com/charmbracelet/log"
	clabcert "github.com/srl-labs/containerlab/cert"
	clabconstants "github.com/srl-labs/containerlab/constants"
	clabexec "github.com/srl-labs/containerlab/exec"
	clablabruntime "github.com/srl-labs/containerlab/labruntime"
	clablinks "github.com/srl-labs/containerlab/links"
	clabnodes "github.com/srl-labs/containerlab/nodes"
	clabnodestailscale "github.com/srl-labs/containerlab/nodes/tailscale"
	clabruntime "github.com/srl-labs/containerlab/runtime"
	clabutils "github.com/srl-labs/containerlab/utils"
	"golang.org/x/sync/errgroup"
)

// DeployResult holds the outcome of a Deploy call.
type DeployResult struct {
	Containers []clabruntime.GenericContainer
	// Apply summarizes the reconciliation of an already deployed lab or the dry-run plan;
	// it is nil when Deploy performed a fresh full deployment.
	Apply *ApplyResult
	// RuntimePlan is the remote resource plan produced by a controller-driven runtime dry-run.
	RuntimePlan *clablabruntime.DeployPlan
}

// Deploy converges the lab to the requested topology. A lab without runtime state is
// deployed from scratch, an already deployed lab is reconciled in place.
func (c *CLab) Deploy(
	ctx context.Context,
	options *DeployOptions,
) (*DeployResult, error) {
	if options == nil {
		var err error
		options, err = NewDeployOptions(0)
		if err != nil {
			return nil, err
		}
	}

	if options.reconfigure {
		if options.dryRun {
			return nil, fmt.Errorf(
				"dry-run cannot be combined with reconfigure: " +
					"reconfigure always destroys and redeploys the full lab",
			)
		}

		containers, err := c.deploy(ctx, options)
		if err != nil {
			return nil, err
		}

		return &DeployResult{Containers: containers}, nil
	}

	if c.LabRuntime != nil && options.dryRun {
		planner, ok := c.LabRuntime.(clablabruntime.TopologyPlanner)
		if !ok {
			return nil, fmt.Errorf("lab runtime %q does not support dry-run", c.globalRuntimeName)
		}

		req, err := c.labRuntimeDeployRequest()
		if err != nil {
			return nil, err
		}
		applyLabRuntimeDeployOptions(&req, options)

		plan, err := planner.Plan(ctx, req)
		if err != nil {
			return nil, err
		}

		return &DeployResult{RuntimePlan: plan}, nil
	}

	currentNodes, err := c.runtimeNodeGroups(ctx)
	if err != nil {
		return nil, err
	}
	initialDeploy, err := c.needsInitialDeploy(currentNodes)
	if err != nil {
		return nil, err
	}
	if initialDeploy {
		if options.dryRun {
			return &DeployResult{
				Apply: &ApplyResult{
					DryRun:      true,
					DeployedLab: true,
					LabName:     c.Config.Name,
				},
			}, nil
		}

		containers, err := c.deploy(ctx, options)
		if err != nil {
			return nil, err
		}

		return &DeployResult{Containers: containers}, nil
	}

	if err := c.checkReconcileDeployOptions(options); err != nil {
		return nil, err
	}

	applyOptions := &ApplyOptions{
		dryRun:             options.dryRun,
		skipPostDeploy:     options.skipPostDeploy,
		skipLabDirFileACLs: options.skipLabDirFileACLs,
		graph:              options.graph,
		finalizeNoop:       true,
		maxWorkers:         options.maxWorkers,
		exportTemplate:     options.exportTemplate,
	}
	applyResult, err := c.apply(ctx, applyOptions, currentNodes)
	if err != nil {
		return nil, err
	}

	if options.dryRun {
		return &DeployResult{Apply: applyResult}, nil
	}

	containers, err := c.ListNodesContainers(ctx)
	if err != nil {
		return nil, err
	}

	return &DeployResult{Containers: containers, Apply: applyResult}, nil
}

// checkReconcileDeployOptions rejects deploy options that only make sense for a fresh
// deployment when deploy is about to reconcile an already deployed lab.
func (c *CLab) checkReconcileDeployOptions(options *DeployOptions) error {
	if c.managementNetworkOverridden {
		return fmt.Errorf(
			"management network overrides require a fresh deployment, but lab %q is already "+
				"deployed; use --reconfigure to destroy and redeploy it",
			c.Config.Name,
		)
	}

	if options.restoreAll != "" || len(options.restoreNodeSnapshots) > 0 {
		return fmt.Errorf(
			"snapshot restore requires a fresh deployment, but lab %q is already deployed; "+
				"use --reconfigure to destroy and redeploy it",
			c.Config.Name,
		)
	}

	if len(c.nodeFilter) > 0 {
		return fmt.Errorf(
			"node filter is not supported when reconciling deployed lab %q: "+
				"running nodes excluded by the filter would be deleted; "+
				"remove the filter or use --reconfigure",
			c.Config.Name,
		)
	}

	return nil
}

// deploy creates a lab that has no managed runtime nodes yet.
// skipcq: GO-R1005
func (c *CLab) deploy( //nolint: funlen
	ctx context.Context,
	options *DeployOptions,
) ([]clabruntime.GenericContainer, error) {
	if c.LabRuntime != nil {
		return c.deployWithLabRuntime(ctx, options)
	}

	var err error

	err = c.ResolveLinks()
	if err != nil {
		return nil, err
	}

	log.FromContext(ctx).Debugf("lab Conf: %+v", c.Config)

	if options.reconfigure {
		_ = c.destroy(ctx, uint(len(c.Nodes)), true)
		log.FromContext(ctx).Info("Removing directory", "path", c.TopoPaths.TopologyLabDir())

		if err := os.RemoveAll(c.TopoPaths.TopologyLabDir()); err != nil {
			return nil, err
		}
	}

	err = c.prepareLabManagementNetwork(ctx)
	if err != nil {
		return nil, err
	}

	if err := c.checkTopologyDefinition(ctx); err != nil {
		return nil, err
	}

	if err := c.prepareDeployArtifacts(ctx, options.skipLabDirFileACLs); err != nil {
		return nil, err
	}

	// Apply snapshot restore configuration to nodes
	if err := c.configureSnapshotRestore(ctx, options); err != nil {
		return nil, err
	}

	nodesWg, execCollection, nodeFailCh, err := c.createNodes(
		ctx,
		options.maxWorkers,
		options.skipPostDeploy,
	)
	if err != nil {
		return nil, err
	}

	if err := waitForNodeDeploy(ctx, nodesWg, nodeFailCh); err != nil {
		return nil, err
	}
	if err := c.syncTailscaleProxy(ctx); err != nil {
		return nil, err
	}
	if err := c.SyncMgmtHostRoutes(ctx); err != nil {
		return nil, err
	}

	// also call deploy on the special nodes endpoints (only host is required for the
	// vxlan stitched endpoints).
	// this must happen after all node workers have finished so that veth pairs created
	// as part of vxlan-stitch links are already deployed before the stitch TC rules are applied.
	eps := c.getSpecialLinkNodes()["host"].GetEndpoints()
	for _, ep := range eps {
		err = ep.Deploy(ctx)
		if err != nil {
			log.FromContext(ctx).Warnf("failed deploying endpoint %s", ep)
		}
	}

	// Stitch links after node workers and host endpoints have finished.
	// The veth pair is already created by node workers and the VxLAN interface is created
	// by host endpoint deploy; Stitch applies the TC redirect rules to bridge them.
	var linkPostDeployWorkers errgroup.Group
	linkPostDeployWorkers.SetLimit(int(options.maxWorkers))
	for _, link := range c.Links {
		linkPostDeployWorkers.Go(func() error {
			if err := link.PostDeploy(ctx); err != nil {
				log.FromContext(ctx).Warnf("failed post-deploying link: %v", err)
			}
			return nil
		})
	}
	_ = linkPostDeployWorkers.Wait()

	execCollection.Log(ctx)

	containers, err := c.finalize(ctx, options.exportTemplate, options.graph)
	if err != nil {
		return nil, err
	}

	// set after finalizing, so a failed impairment doesn't skip the lab's exports and state
	if err := clablinks.ApplyLinkImpairments(ctx, linksEndpoints(c.Links)); err != nil {
		return nil, err
	}

	return containers, nil
}

func waitForNodeDeploy(
	ctx context.Context,
	nodesWg *sync.WaitGroup,
	nodeFailCh chan error,
) error {
	if nodesWg != nil {
		nodesWg.Wait()
	}

	close(nodeFailCh)

	// Cancellation takes precedence over errors caused by workers unwinding, and
	// prevents post-deploy work from running against a partial lab.
	if err := ctx.Err(); err != nil {
		return err
	}

	var nodeFailErrs []error
	for nodeErr := range nodeFailCh {
		nodeFailErrs = append(nodeFailErrs, nodeErr)
	}
	if len(nodeFailErrs) > 0 {
		return fmt.Errorf(
			"deployment failed for one or more nodes: %w",
			errors.Join(nodeFailErrs...),
		)
	}

	return nil
}

// prepareLabManagementNetwork creates the management networks that are in use
// and allocates addresses for the nodes attached to them.
func (c *CLab) prepareLabManagementNetwork(
	ctx context.Context,
	existing ...clabtypes.ExistingAddress,
) error {
	if err := c.CreateNetwork(ctx); err != nil {
		return err
	}

	if err := c.allocateLabManagementIPs(ctx, existing); err != nil {
		return err
	}

	return c.setMgmtNetLinkBridges()
}

func (c *CLab) allocateLabManagementIPs(
	ctx context.Context,
	existing []clabtypes.ExistingAddress,
) error {
	preferred := make(map[string]clabtypes.NodeAddresses)
	state, err := c.LoadState()
	if err != nil {
		log.FromContext(ctx).Warn("Ignoring preferred management addresses", "error", err)
	}

	if state != nil {
		for name, addresses := range state.IPAM {
			preferred[name] = addresses
		}
	}

	for _, m := range c.allMgmtNetworks() {
		if c.skipMgmtNetwork(m) {
			continue
		}
		nodes := c.mgmtNetNodes(m)
		if m.IPAM.Provider == clabtypes.IPAMProviderRuntime || len(nodes) == 0 {
			continue
		}

		reserved, err := c.collectReservedManagementAddresses(ctx, m, existing)
		if err != nil {
			return err
		}

		err = mgmt.AllocateManagementIPs(
			ctx,
			m,
			nodes,
			clabtypes.AllocationOptions{
				Existing:  existing,
				Preferred: preferred,
				Reserved:  reserved,
			},
		)
		if err != nil {
			return err
		}
	}

	return nil
}

func (c *CLab) collectReservedManagementAddresses(
	ctx context.Context,
	m *clabtypes.MgmtNet,
	existing []clabtypes.ExistingAddress,
) ([]netip.Addr, error) {
	var subnets []netip.Prefix
	for _, value := range []string{m.IPv4Subnet, m.IPv6Subnet} {
		if value == "" {
			continue
		}
		subnet, err := netip.ParsePrefix(value)
		if err != nil {
			return nil, fmt.Errorf("management subnet %q: %w", value, err)
		}
		subnets = append(subnets, subnet)
	}
	occupied, err := c.globalRuntime().NetworkAddresses(ctx, subnets)
	if err != nil {
		return nil, err
	}
	type ownerAddress struct {
		containerID string
		address     netip.Addr
	}
	reused := make(map[ownerAddress]bool, len(existing))
	for _, entry := range existing {
		if entry.ContainerID != "" {
			reused[ownerAddress{entry.ContainerID, entry.Address}] = true
		}
	}

	var reserved []netip.Addr
	for _, entry := range occupied {
		if entry.NetworkName == m.Network &&
			reused[ownerAddress{entry.ContainerID, entry.Address}] {
			continue
		}
		reserved = append(reserved, entry.Address)
	}
	return reserved, nil
}

func (c *CLab) prepareDeployArtifacts(ctx context.Context, skipLabDirFileACLs bool) error {
	if err := c.loadKernelModules(ctx); err != nil {
		return err
	}

	c.prepareLabDirectory(ctx, skipLabDirFileACLs)

	if err := c.createPlaceholderArtifacts(); err != nil {
		return err
	}

	if err := c.setupNodeAuth(ctx); err != nil {
		return err
	}

	c.populateExtraHosts(ctx)

	return nil
}

func (c *CLab) prepareLabDirectory(ctx context.Context, skipFileACLs bool) {
	log.FromContext(ctx).Info("Creating lab directory", "path", c.TopoPaths.TopologyLabDir())
	clabutils.CreateDirectory(c.TopoPaths.TopologyLabDir(), clabconstants.PermissionsDirDefault)

	if skipFileACLs {
		return
	}

	if err := clabutils.AdjustFileACLs(c.TopoPaths.TopologyLabDir()); err != nil {
		log.FromContext(ctx).Infof("unable to adjust Labdir file ACLs: %v", err)
	}
}

func (c *CLab) createPlaceholderArtifacts() error {
	clabutils.CreateDirectory(
		c.TopoPaths.CABaseDir(),
		clabconstants.PermissionsOpen,
	)

	paths := []string{
		c.TopoPaths.AnsibleInventoryFileAbsPath(),
		c.TopoPaths.NornirSimpleInventoryFileAbsPath(),
		c.TopoPaths.TopoExportFile(),
	}

	for _, path := range paths {
		if err := createEmptyFile(path); err != nil {
			return err
		}
	}

	return nil
}

func createEmptyFile(path string) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}

	return f.Close()
}

func (c *CLab) setupNodeAuth(ctx context.Context) error {
	if err := c.certificateAuthoritySetup(); err != nil {
		return err
	}

	var err error
	c.SSHPubKeys, err = c.RetrieveSSHPubKeys(ctx)
	if err != nil {
		log.FromContext(ctx).Warn(err)
	}

	return c.createAuthzKeysFile()
}

func (c *CLab) populateExtraHosts(ctx context.Context) {
	extraHosts := make([]string, 0, len(c.Nodes))

	for _, nodeName := range sortedNodeNames(c.Nodes) {
		n := c.Nodes[nodeName]
		if n.Config().MgmtIPv4Address != "" {
			log.FromContext(ctx).Debugf("Adding static ipv4 /etc/hosts entry for %s:%s",
				n.Config().ShortName, n.Config().MgmtIPv4Address)
			extraHosts = append(extraHosts, n.Config().ShortName+":"+n.Config().MgmtIPv4Address)
		}
		if n.Config().MgmtIPv6Address != "" {
			log.FromContext(ctx).Debugf("Adding static ipv6 /etc/hosts entry for %s:%s",
				n.Config().ShortName, n.Config().MgmtIPv6Address)
			extraHosts = append(extraHosts, n.Config().ShortName+":"+n.Config().MgmtIPv6Address)
		}
	}

	for _, nodeName := range sortedNodeNames(c.Nodes) {
		n := c.Nodes[nodeName]
		if !strings.HasPrefix(n.Config().NetworkMode, "container:") {
			n.Config().ExtraHosts = extraHosts
		}
	}
}

// certificateAuthoritySetup sets up the certificate authority parameters.
func (c *CLab) certificateAuthoritySetup() error {
	// init the Cert storage and CA
	c.Cert.CertStorage = clabcert.NewLocalDirCertStorage(c.TopoPaths)
	c.Cert.CA = clabcert.NewCA()

	s := c.Config.Settings

	// Set defaults for the CA parameters
	keySize := 0 // 0 selects the default key size of the key algorithm
	var keyAlgorithm string
	validityDuration := time.Until(time.Now().AddDate(1, 0, 0)) // 1 year as default
	var extCACert, extCAKey string

	// check that Settings.CertificateAuthority exists.
	if s != nil && s.CertificateAuthority != nil {
		// if ValidityDuration is set use the value
		if s.CertificateAuthority.ValidityDuration != 0 {
			validityDuration = s.CertificateAuthority.ValidityDuration
		}

		// if KeyLength is set use the value
		if s.CertificateAuthority.KeySize != 0 {
			keySize = s.CertificateAuthority.KeySize
		}

		// if KeyAlgorithm is set use the value
		keyAlgorithm = s.CertificateAuthority.KeyAlgorithm

		// if external CA cert and key are set, propagate to topopaths
		extCACert = s.CertificateAuthority.Cert
		extCAKey = s.CertificateAuthority.Key
	}

	if !clabcert.IsValidKeyAlgorithm(keyAlgorithm) {
		return fmt.Errorf(
			"invalid certificate-authority key-algorithm %q, supported algorithms: %s, %s",
			keyAlgorithm,
			clabcert.KeyAlgorithmRSA,
			clabcert.KeyAlgorithmECDSA,
		)
	}

	if !clabcert.IsValidKeySize(keyAlgorithm, keySize) {
		return fmt.Errorf(
			"invalid certificate-authority key-size %d for key-algorithm %q, supported ECDSA key sizes: 256, 384, 521",
			keySize,
			keyAlgorithm,
		)
	}

	// override external ca and key from env vars
	if v := os.Getenv("CLAB_CA_KEY_FILE"); v != "" {
		extCAKey = v
	}

	if v := os.Getenv("CLAB_CA_CERT_FILE"); v != "" {
		extCACert = v
	}

	if extCACert != "" && extCAKey != "" {
		err := c.TopoPaths.SetExternalCaFiles(extCACert, extCAKey)
		if err != nil {
			return err
		}
	}

	// define the attributes used to generate the CA Cert
	caCertInput := &clabcert.CACSRInput{
		CommonName:   c.Config.Name + " lab CA",
		Country:      "US",
		Expiry:       validityDuration,
		Organization: "containerlab",
		KeySize:      keySize,
		KeyAlgorithm: keyAlgorithm,
	}

	return c.LoadOrGenerateCA(caCertInput)
}

// createNodes schedules nodes creation and returns a waitgroup for all nodes
// with the exec collection created from the exec config of each node.
// The exec collection is returned to the caller to ensure that the execution log
// is printed after the nodes are created.
// Nodes interdependencies are created in this function.
func (c *CLab) createNodes(
	ctx context.Context,
	maxWorkers uint,
	skipPostDeploy bool,
) (*sync.WaitGroup, *clabexec.ExecCollection, chan error, error) {
	for _, node := range c.Nodes {
		c.dependencyManager.AddNode(node)
	}

	// nodes with static mgmt IP should be scheduled before the dynamic ones
	err := c.createStaticDynamicDependency()
	if err != nil {
		return nil, nil, nil, err
	}

	// create user-defined node dependencies done with `wait-for` property of the deployment stage
	err = c.createWaitForDependency()
	if err != nil {
		return nil, nil, nil, err
	}

	// make network namespace shared containers start in the right order
	c.createNamespaceSharingDependency(ctx)

	// Add possible additional dependencies here

	// make sure that there are no unresolvable dependencies, which would deadlock.
	err = c.dependencyManager.CheckAcyclicity(ctx)
	if err != nil {
		return nil, nil, nil, err
	}

	// Buffered so workers never block reporting a failure (at most one failure path per node).
	// With zero nodes, nothing sends on this channel; an empty buffer is fine.
	nodeFailCh := make(chan error, len(c.Nodes))

	// start scheduling
	NodesWg, execCollection := c.scheduleNodes(ctx, int(maxWorkers), skipPostDeploy, nodeFailCh)

	return NodesWg, execCollection, nodeFailCh, nil
}

// DeployNodes runs the node creation phase for the selected nodes.
func (c *CLab) DeployNodes(
	ctx context.Context,
	nodeNames []string,
	maxWorkers uint,
) error {
	return c.deployNodes(ctx, nodeNames, maxWorkers, nil)
}

// deployApplyNodes schedules starts and creates together: a new sidecar can
// depend on a stopped target, and a stopped node can depend on a new target.
func (c *CLab) deployApplyNodes(ctx context.Context, plan *applyPlan, maxWorkers uint) error {
	nodeNames := sortedStringSet(
		unionStringSets(plan.addedNodeSet, plan.recreatedNodeSet, plan.startNodeSet),
	)
	return c.deployNodes(ctx, nodeNames, maxWorkers, plan.startNodeSet)
}

func (c *CLab) deployNodes(
	ctx context.Context,
	nodeNames []string,
	maxWorkers uint,
	startNodeSet map[string]struct{},
) error {
	if len(nodeNames) == 0 {
		return nil
	}

	if maxWorkers == 0 || int(maxWorkers) > len(nodeNames) {
		maxWorkers = uint(len(nodeNames))
	}
	if _, err := c.networkModeNodeOrder(nodeNames); err != nil {
		return err
	}

	input := make(chan string)
	errCh := make(chan error, len(nodeNames))
	completed := make(map[string]*nodeDeployCompletion, len(nodeNames))
	for _, name := range nodeNames {
		completed[name] = &nodeDeployCompletion{done: make(chan struct{})}
	}
	finish := func(name string, err error) {
		completed[name].err = err
		close(completed[name].done)
		errCh <- err
	}

	for range maxWorkers {
		go func() {
			for nodeName := range input {
				if _, start := startNodeSet[nodeName]; start {
					log.FromContext(ctx).Info("Starting stopped node", "node", nodeName)
					err := c.Nodes[nodeName].Start(ctx)
					if err != nil {
						err = fmt.Errorf("failed starting node %q: %w", nodeName, err)
					}
					finish(nodeName, err)
					continue
				}
				log.FromContext(ctx).Info("Creating node", "node", nodeName)
				finish(nodeName, c.deployNode(ctx, c.Nodes[nodeName]))
			}
		}()
	}

	// Wait outside the worker pool. Targets in this operation signal completion
	// directly, avoiding runtime polling and propagating failures to dependents.
	var feedWg sync.WaitGroup
	for _, nodeName := range nodeNames {
		feedWg.Add(1)
		go func(nodeName string) {
			defer feedWg.Done()
			if err := c.waitForNodeDeployTarget(ctx, nodeName, completed); err != nil {
				finish(nodeName, err)
				return
			}
			select {
			case input <- nodeName:
			case <-ctx.Done():
				finish(nodeName, ctx.Err())
			}
		}(nodeName)
	}
	go func() {
		feedWg.Wait()
		close(input)
	}()

	var errs []error
	for range nodeNames {
		if err := <-errCh; err != nil {
			errs = append(errs, err)
		}
	}

	if len(errs) > 0 {
		return errors.Join(errs...)
	}

	return nil
}

type nodeDeployCompletion struct {
	done chan struct{}
	// Closing done publishes err to dependent goroutines.
	err error
}

func (c *CLab) waitForNodeDeployTarget(
	ctx context.Context,
	name string,
	completed map[string]*nodeDeployCompletion,
) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	target := networkModeContainerTarget(c.Nodes[name].Config().NetworkMode)
	if target == "" {
		target = c.Nodes[name].Config().Labels[clabnodestailscale.ParentLabel]
	}
	if completion, selected := completed[target]; selected {
		select {
		case <-completion.done:
			if completion.err != nil {
				return fmt.Errorf(
					"node %q depends on failed node %q: %w",
					name,
					target,
					completion.err,
				)
			}
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return c.waitForApplyNetworkModeTarget(ctx, name)
}

// waitForApplyNetworkModeTarget waits until a node's network-mode:
// container:<target> target is running, so apply's incremental deploy never
// races a newly created or recreated target against its dependent. The
// target may be a node in this same apply call (added or recreated
// alongside the dependent) or, like fresh deploy, an external container not
// managed by this topology.
func (c *CLab) waitForApplyNetworkModeTarget(ctx context.Context, nodeName string) error {
	node, exists := c.Nodes[nodeName]
	if !exists {
		return nil
	}

	target := networkModeContainerTarget(node.Config().NetworkMode)
	if target == "" {
		return nil
	}

	targetNode, internal := c.Nodes[target]
	if !internal {
		return c.waitForExternalNodeDependencies(ctx, nodeName)
	}

	runtime := c.globalRuntime()
	if runtime == nil {
		return fmt.Errorf("container runtime is not initialized")
	}

	return clabruntime.WaitForContainerRunning(ctx, runtime, targetNode.Config().LongName, nodeName)
}

func (c *CLab) deployNode(ctx context.Context, node clabnodes.Node) error {
	nodeName := node.GetShortName()
	if err := node.PreDeploy(ctx, &clabnodes.PreDeployParams{
		Cert:         c.Cert,
		TopologyName: c.Config.Name,
		TopoPaths:    c.TopoPaths,
		SSHPubKeys:   c.SSHPubKeys,
	}); err != nil {
		return fmt.Errorf("node %q pre-deploy: %w", nodeName, err)
	}

	if err := node.Deploy(ctx, &clabnodes.DeployParams{Nodes: c.Nodes}); err != nil {
		return fmt.Errorf("node %q deploy: %w", nodeName, err)
	}

	if err := node.UpdateConfigWithRuntimeInfo(ctx); err != nil {
		log.FromContext(ctx).Errorf(
			"failed to update node runtime information for node %s: %v",
			nodeName,
			err,
		)
	}

	return nil
}

// DeployLinks deploys selected links through their endpoints and runs their post-deploy hooks.
func (c *CLab) DeployLinks(ctx context.Context, links []clablinks.Link) error {
	return c.deployLinks(ctx, links, nil)
}

func (c *CLab) deployLinks(
	ctx context.Context,
	links []clablinks.Link,
	additionalNodeNames []string,
) error {
	touchedNodes := make(map[string]struct{}, len(additionalNodeNames))
	for _, nodeName := range additionalNodeNames {
		touchedNodes[nodeName] = struct{}{}
	}
	for _, link := range links {
		log.FromContext(ctx).Info("Creating link", "link", applyLinkName(link))

		for _, ep := range clablinks.RuntimeEndpoints(link) {
			if err := ep.Deploy(ctx); err != nil {
				return fmt.Errorf("failed deploying link %s: %w", applyLinkName(link), err)
			}
			touchedNodes[ep.GetNode().GetShortName()] = struct{}{}
		}

		if err := link.PostDeploy(ctx); err != nil {
			return fmt.Errorf("failed post-deploying link %s: %w", applyLinkName(link), err)
		}
	}

	for _, nodeName := range sortedStringSet(touchedNodes) {
		node, exists := c.Nodes[nodeName]
		if !exists {
			continue
		}
		if err := node.PostDeployEndpoints(ctx); err != nil {
			return fmt.Errorf("node %q post-deploy links: %w", nodeName, err)
		}
	}

	return nil
}

func (c *CLab) postDeployApplyNodes(
	ctx context.Context,
	nodeNames []string,
	skipPostDeploy bool,
) error {
	execCollection := clabexec.NewExecCollection()

	for _, nodeName := range nodeNames {
		node := c.Nodes[nodeName]

		if !skipPostDeploy {
			if err := node.PostDeploy(
				ctx,
				&clabnodes.PostDeployParams{Nodes: c.Nodes},
			); err != nil {
				return fmt.Errorf("node %q post-deploy: %w", nodeName, err)
			}
		}

		if err := node.RunExecFromConfig(ctx, execCollection); err != nil {
			log.FromContext(ctx).Errorf("failed to run exec commands for %s: %v", nodeName, err)
		}
	}

	execCollection.Log(ctx)

	return nil
}

func (c *CLab) finalize(
	ctx context.Context,
	exportTemplate string,
	graph bool,
) ([]clabruntime.GenericContainer, error) {
	if err := c.GenerateInventories(); err != nil {
		return nil, err
	}

	topoDataF, err := os.Create(c.TopoPaths.TopoExportFile())
	if err != nil {
		return nil, err
	}
	defer topoDataF.Close()

	if err := c.GenerateExports(ctx, topoDataF, exportTemplate); err != nil {
		return nil, err
	}

	if graph {
		if err := c.GenerateDotGraph(ctx); err != nil {
			log.FromContext(ctx).Error(err)
		}
	}

	containers, err := c.ListNodesContainers(ctx)
	if err != nil {
		return nil, err
	}

	if !c.mgmtNetworksSkipped() {
		log.FromContext(ctx).Info("Adding host entries", "path", "/etc/hosts")
		if err := c.appendHostsFileEntries(ctx); err != nil {
			log.FromContext(ctx).Errorf("failed to create hosts file: %v", err)
		}
	}

	log.FromContext(ctx).Info("Adding SSH config for nodes", "path", c.TopoPaths.SSHConfigPath())
	if err := c.addSSHConfig(ctx); err != nil {
		log.FromContext(ctx).Errorf("failed to create ssh config file: %v", err)
	}

	c.writeState(ctx)

	return containers, nil
}

func (c *CLab) writeState(ctx context.Context) {
	if err := c.WriteState(ctx); err != nil {
		log.FromContext(ctx).Warnf("failed to write state file: %v", err)
	}
}

// configureSnapshotRestore configures nodes for snapshot restoration.
// It resolves snapshot files for each node and adds the necessary volume mounts
// and environment variables to restore from snapshots.
func (c *CLab) configureSnapshotRestore(ctx context.Context, options *DeployOptions) error {
	// Build restore map from per-node specifications
	restoreMap := make(map[string]string)
	for _, mapping := range options.restoreNodeSnapshots {
		parts := strings.SplitN(mapping, "=", 2)
		if len(parts) != 2 {
			return fmt.Errorf("invalid restore format: %s (expected: node=path)", mapping)
		}
		restoreMap[parts[0]] = parts[1]
	}

	// Track statistics for logging
	var restoredCount, freshCount int

	// Configure each node
	for _, node := range c.Nodes {
		nodeName := node.Config().ShortName

		// Resolve snapshot path for this node
		snapshotPath, shouldRestore := resolveNodeSnapshot(
			ctx,
			nodeName,
			restoreMap,
			options.restoreAll,
		)

		if shouldRestore {
			// Validate snapshot file exists
			if _, err := os.Stat(snapshotPath); os.IsNotExist(err) {
				return fmt.Errorf("snapshot file not found for node %s: %s", nodeName, snapshotPath)
			}

			// Get absolute path for bind mount
			absPath, err := filepath.Abs(snapshotPath)
			if err != nil {
				return fmt.Errorf("failed to get absolute path for %s: %w", snapshotPath, err)
			}

			// Add volume mount for snapshot (read-only)
			node.Config().Binds = append(node.Config().Binds,
				fmt.Sprintf("%s:/snapshot.tar:ro", absPath))

			// Add restore environment variable
			if node.Config().Env == nil {
				node.Config().Env = make(map[string]string)
			}
			node.Config().Env["RESTORE_SNAPSHOT"] = "1"

			log.FromContext(ctx).Infof("Node %s will restore from: %s", nodeName, snapshotPath)
			restoredCount++
		} else {
			freshCount++
		}
	}

	// Log deployment mode summary if any restores are configured
	if restoredCount > 0 {
		log.FromContext(ctx).Infof(
			"Deploying %d nodes from snapshots, %d nodes fresh",
			restoredCount,
			freshCount,
		)
	}

	return nil
}

// resolveNodeSnapshot determines the snapshot file path for a given node.
// Priority: per-node override > restore-all directory > none.
func resolveNodeSnapshot(
	ctx context.Context,
	nodeName string,
	restoreMap map[string]string,
	restoreAll string,
) (string, bool) {
	// 1. Check per-node overrides first (highest priority)
	if snapshotPath, ok := restoreMap[nodeName]; ok {
		return snapshotPath, true
	}

	// 2. Check restore-all directory
	if restoreAll != "" {
		// Look for {nodename}.tar in directory
		snapshotPath := filepath.Join(restoreAll, nodeName+".tar")
		if _, err := os.Stat(snapshotPath); err == nil {
			return snapshotPath, true
		}

		// Not found - this is OK, just deploy normally
		log.FromContext(ctx).Debugf(
			"No snapshot found for node %s in %s, deploying normally",
			nodeName,
			restoreAll,
		)
		return "", false
	}

	// 3. No restore specified
	return "", false
}
