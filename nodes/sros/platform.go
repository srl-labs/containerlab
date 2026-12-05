// Copyright 2026 Nokia
// Licensed under the BSD 3-Clause License.
// SPDX-License-Identifier: BSD-3-Clause

package sros

import (
	"time"

	clabnodes "github.com/srl-labs/containerlab/nodes"
)

// srosPlatform holds the per-kind values of the single-container SR OS kinds in this package.
// The registry constructor picks the platform, so it is fixed before Init runs.
type srosPlatform struct {
	kind            string
	productName     string // used in user-facing messages
	imageTitle      string // expected org.opencontainers.image.title label
	readyTimeout    time.Duration
	interfaceHelp   string
	linkApplyMode   clabnodes.LinkApplyMode
	fallbackVersion string // used when the version can't be read from the image
	cvsr            bool
	// preferIPv4Mgmt makes MgmtIPAddr return the IPv4 address first.
	preferIPv4Mgmt bool
}

var srsimPlatform = &srosPlatform{
	kind:            kindNames[0],
	productName:     "SR-SIM",
	imageTitle:      srosImageTitle,
	readyTimeout:    readyTimeout,
	interfaceHelp:   InterfaceHelp,
	linkApplyMode:   clabnodes.LinkApplyModeLive,
	fallbackVersion: srosDefaultVersion,
}

// plat returns the node's platform. A nil platform is SR-SIM, so nodes built with new(sros)
// (component nodes, tests) keep the SR-SIM behaviour.
func (n *sros) plat() *srosPlatform {
	if n.platform == nil {
		return srsimPlatform
	}

	return n.platform
}
