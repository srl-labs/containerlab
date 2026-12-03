// Copyright 2026 Nokia
// Licensed under the BSD 3-Clause License.
// SPDX-License-Identifier: BSD-3-Clause

package bridge

import (
	"context"
	"os"

	"github.com/charmbracelet/log"
	"github.com/vishvananda/netlink"
)

const (
	// groupFwdEnvVar set to "disable" stops containerlab from setting the group_fwd_mask of the
	// bridge ports it attaches.
	groupFwdEnvVar = "CLAB_BRIDGE_GROUP_FWD"

	// groupFwdMask has the bits of the link-local addresses 01:80:c2:00:00:0N that a Linux
	// bridge consumes instead of forwarding, and that the kernel lets a bridge port forward:
	// STP (N=0, bit 0x1), 802.1X PAE (N=3, bit 0x8), slow protocols such as LACP, EFM-OAM and
	// ESMC (N=2, bit 0x4) and LLDP (N=14, bit 0x4000). Pause frames (N=1) can't be forwarded.
	groupFwdMask uint16 = 0x400d
)

// attachPort attaches port to the bridge br and lets the port forward the layer 2 control
// frames of groupFwdMask, unless that is disabled by groupFwdEnvVar. The mask is set on the
// ports rather than on the bridge, since the kernel only accepts the STP and LACP bits on
// ports, and the bridge itself, which may exist outside of containerlab, stays as it is.
func attachPort(ctx context.Context, port, br netlink.Link) error {
	if err := netlink.LinkSetMaster(port, br); err != nil {
		return err
	}

	if os.Getenv(groupFwdEnvVar) == "disable" {
		return nil
	}

	// a kernel without per-port group_fwd_mask (before 4.15) still passes traffic
	if err := netlink.LinkSetBRSlaveGroupFwdMask(port, groupFwdMask); err != nil {
		log.FromContext(ctx).Warn(
			"failed to set group_fwd_mask on bridge port, layer 2 control frames are not forwarded",
			"port", port.Attrs().Name, "bridge", br.Attrs().Name, "error", err,
		)
	}

	return nil
}
