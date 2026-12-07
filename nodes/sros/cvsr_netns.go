// Copyright 2026 Nokia
// Licensed under the BSD 3-Clause License.
// SPDX-License-Identifier: BSD-3-Clause

package sros

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strconv"
	"strings"

	"github.com/containernetworking/plugins/pkg/ns"
	clabconstants "github.com/srl-labs/containerlab/constants"
	clabnodes "github.com/srl-labs/containerlab/nodes"
	clabnodesstate "github.com/srl-labs/containerlab/nodes/state"
	clabruntime "github.com/srl-labs/containerlab/runtime"
	clabtypes "github.com/srl-labs/containerlab/types"
	"github.com/vishvananda/netlink"
)

const (
	cvsrNetnsImage = "alpine:3"
	cvsrNetnsType  = "cvsr-netns"
)

func (n *sros) GetImages(ctx context.Context) map[string]string {
	images := n.DefaultNode.GetImages(ctx)
	if n.plat().cvsr {
		images["network namespace holder image"] = cvsrNetnsImage
	}

	return images
}

func (n *sros) cvsrNetnsConfig() *clabtypes.NodeConfig {
	cfg := n.newNetnsConfig()
	cfg.Labels[clabconstants.NodeType] = cvsrNetnsType
	cfg.NodeType = cvsrNetnsType
	cfg.Image = cvsrNetnsImage
	cfg.Hostname = n.Cfg.GetHostname()
	cfg.Entrypoint = ""
	cfg.Cmd = "sleep infinity"
	maps.DeleteFunc(
		cfg.Sysctls,
		func(key, _ string) bool { return !strings.HasPrefix(key, "net.") },
	)

	return cfg
}

func (n *sros) cvsrContainerConfig() *clabtypes.NodeConfig {
	cfg := *n.Cfg
	cfg.NetworkMode = "container:" + n.netnsNode.GetShortName()
	cfg.DNS = nil
	cfg.ExtraHosts = nil
	cfg.MacAddress = ""
	cfg.PortBindings = nil
	cfg.PortSet = nil
	cfg.Sysctls = maps.Clone(cfg.Sysctls)
	maps.DeleteFunc(cfg.Sysctls, func(key, _ string) bool {
		return strings.HasPrefix(key, "net.")
	})

	return &cfg
}

// cvsrNetns returns the holder, if present. A container deployed before this
// change keeps its own namespace until it is recreated.
func (n *sros) cvsrNetns(ctx context.Context) *clabnodes.NetnsHolder {
	if !n.plat().cvsr || n.netnsNode == nil || n.netnsNode.GetRuntime() == nil ||
		n.netnsNode.GetContainerStatus(ctx) == clabruntime.NotFound {
		return nil
	}

	return n.netnsNode
}

func (n *sros) deployCVSRNetns(ctx context.Context, params *clabnodes.DeployParams) error {
	if err := n.checkCVSRMgmtAddress(); err != nil {
		return err
	}

	// Management IPAM runs after Init; the holder must get the finalized config.
	*n.netnsNode.Config() = *n.cvsrNetnsConfig()
	if err := n.netnsNode.Deploy(ctx, params); err != nil {
		return fmt.Errorf("deploy cVSR network namespace: %w", err)
	}
	n.cvsrPendingStart = true

	return nil
}

func (n *sros) startStagedCVSR(ctx context.Context) error {
	names := n.endpointNames()
	if err := n.netnsNode.ExecFunction(ctx, func(_ ns.NetNS) error {
		for _, name := range append([]string{"eth0"}, names...) {
			if _, err := netlink.LinkByName(name); err != nil {
				return fmt.Errorf("cVSR cannot start before %q is attached: %w", name, err)
			}
		}

		return nil
	}); err != nil {
		return err
	}

	// Apply may have parked the endpoints before PreDeploy and restored them only
	// now. Generate values.cfg from the final local links in the holder.
	if err := n.writeVSRValues(ctx); err != nil {
		return err
	}
	n.Cfg.Env[clabconstants.ClabEnvIntfs] = strconv.Itoa(len(names))

	id, err := n.Runtime.CreateContainer(ctx, n.cvsrContainerConfig())
	if err != nil {
		return err
	}

	if _, err := n.Runtime.StartContainer(ctx, id, n); err != nil {
		return err
	}

	n.cvsrPendingStart = false
	n.SetState(clabnodesstate.Deployed)

	return n.UpdateConfigWithRuntimeInfo(ctx)
}

// GetLinkNamespace lets link operations use the cVSR holder without treating the NOS as running.
func (n *sros) GetLinkNamespace(ctx context.Context) clabnodes.Node {
	if holder := n.cvsrNetns(ctx); holder != nil {
		return holder
	}

	return nil
}

func (n *sros) GetReconcilePlan(
	ctx context.Context,
	diff *clabtypes.TopologyDiff,
) (*clabnodes.ReconcileResult, error) {
	if n.plat().cvsr && n.GetContainerStatus(ctx) == clabruntime.NotFound &&
		n.cvsrNetns(ctx) != nil {
		// A failed link phase may have left only the holder to recreate.
		return &clabnodes.ReconcileResult{Action: clabtypes.TopologyDiffActionRecreate}, nil
	}

	return n.DefaultNode.GetReconcilePlan(ctx, diff)
}

func (n *sros) getCVSRContainers(ctx context.Context) ([]clabruntime.GenericContainer, error) {
	containers, err := n.DefaultNode.GetContainers(ctx)
	if err != nil && !errors.Is(err, clabnodes.ErrContainersNotFound) {
		return nil, err
	}

	holder, holderErr := n.netnsNode.GetContainers(ctx)
	if errors.Is(holderErr, clabnodes.ErrContainersNotFound) {
		return containers, err
	}
	if holderErr != nil {
		return nil, holderErr
	}
	if len(containers) == 0 {
		// The initial link phase can query management before the cVSR exists.
		return holder, nil
	}

	containers[0].NetworkName = holder[0].NetworkName
	containers[0].NetworkSettings = holder[0].NetworkSettings
	containers[0].Ports = holder[0].Ports

	return containers, nil
}
