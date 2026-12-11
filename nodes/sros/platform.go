// Copyright 2026 Nokia
// Licensed under the BSD 3-Clause License.
// SPDX-License-Identifier: BSD-3-Clause

package sros

import (
	"context"
	"time"

	clabnodes "github.com/srl-labs/containerlab/nodes"
)

// readyProbe is one command Ready runs inside the container. The first command that exits 0
// means the node accepts configuration.
type readyProbe struct {
	cmd   string
	label string
}

// srosPlatform holds the per-kind values of the single-container SR OS kinds in this package.
// The registry constructor picks the platform, so it is fixed before Init runs.
//
// The fields below are the places a kind joins a method it otherwise shares: startup files,
// the ready wait, deployment checks, and start. A nil func skips that step. Methods a kind
// replaces outright stay gated by cvsr: Init, Deploy, Delete, and the interface names.
type srosPlatform struct {
	kind            string
	productName     string // used in user-facing messages
	imageTitle      string // expected org.opencontainers.image.title label
	readyTimeout    time.Duration
	readyProbes     []readyProbe
	interfaceHelp   string
	linkApplyMode   clabnodes.LinkApplyMode
	fallbackVersion string // used when the version can't be read from the image
	cvsr            bool
	// preferIPv4Mgmt makes MgmtIPAddr return the IPv4 address first.
	preferIPv4Mgmt bool

	// requireSlot makes PreDeploy fail when NOKIA_SROS_SLOT is empty.
	requireSlot bool
	// mountLicense copies the topology license to <labdir>/license.key and bind-mounts it.
	// A kind that places the license itself leaves this false.
	mountLicense bool
	// chassisInfo copies chassis_info.json out of the image during PreDeploy.
	chassisInfo bool

	// checkDeploy runs from CheckDeploymentConditions after the shared kernel and slot checks.
	checkDeploy func(*sros, context.Context) error
	// onEndpoints runs from PostDeployEndpoints before the shared management-interface fixup.
	onEndpoints func(*sros, context.Context) error
	// beforeStart runs from Start before the container is started.
	beforeStart func(*sros, context.Context) error
}

var srsimPlatform = &srosPlatform{
	kind:            kindNames[0],
	productName:     "SR-SIM",
	imageTitle:      srosImageTitle,
	readyTimeout:    readyTimeout,
	readyProbes:     srsimReadyProbes,
	interfaceHelp:   InterfaceHelp,
	linkApplyMode:   clabnodes.LinkApplyModeLive,
	fallbackVersion: srosDefaultVersion,
	requireSlot:     true,
	mountLicense:    true,
	chassisInfo:     true,
}

// srsimReadyProbes are the SR-SIM processes that mean the node can take configuration.
var srsimReadyProbes = []readyProbe{
	{cmd: readyCmdCpm, label: "CPM"},
	{cmd: readyCmdBoth, label: "BOTH"},
	{cmd: readyCmdIom, label: "IOM"},
}

// plat returns the node's platform. A nil platform is SR-SIM, so nodes built with new(sros)
// (component nodes, tests) keep the SR-SIM behaviour.
func (n *sros) plat() *srosPlatform {
	if n.platform == nil {
		return srsimPlatform
	}

	return n.platform
}

// srsimLicenseBind reports whether PreDeploy bind-mounts <labdir>/license.key into this node.
func (n *sros) srsimLicenseBind() bool {
	return n.plat().mountLicense && n.Cfg.License != "" && (n.isCPM("") || n.isStandaloneNode())
}
