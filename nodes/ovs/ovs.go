// Copyright 2020 Nokia
// Licensed under the BSD 3-Clause License.
// SPDX-License-Identifier: BSD-3-Clause

package ovs

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"os/exec"
	"regexp"
	"strings"

	"github.com/charmbracelet/log"
	"github.com/containernetworking/plugins/pkg/ns"
	goOvs "github.com/digitalocean/go-openvswitch/ovs"
	clabconstants "github.com/srl-labs/containerlab/constants"
	clabexec "github.com/srl-labs/containerlab/exec"
	clabinternalslices "github.com/srl-labs/containerlab/internal/slices"
	clablinks "github.com/srl-labs/containerlab/links"
	clabnodes "github.com/srl-labs/containerlab/nodes"
	clabnodesbridge "github.com/srl-labs/containerlab/nodes/bridge"
	clabnodesstate "github.com/srl-labs/containerlab/nodes/state"
	clabruntime "github.com/srl-labs/containerlab/runtime"
	clabtypes "github.com/srl-labs/containerlab/types"
	clabutils "github.com/srl-labs/containerlab/utils"
	"github.com/vishvananda/netlink"
)

const (
	ovsEndpointExtID = "containerlab-endpoint"
	// ovsTimeoutSeconds bounds ovs-vsctl calls, which wait forever when ovs-vswitchd is down.
	ovsTimeoutSeconds = 30
)

// clabAutoPort matches the random netdev name used when the topology interface name is not a
// valid Linux name. Those netdevs are what Open vSwitch records as the port name.
var clabAutoPort = regexp.MustCompile(`^clab-[0-9a-f]{8}$`)

// KindName is the name of the ovs-bridge kind.
const KindName = "ovs-bridge"

var kindNames = []string{KindName}

const (
	// createdBridgeKey is the external_ids key that marks the bridges containerlab created, like
	// the containerlab:bridge alias of a Linux bridge. A bridge without it is never deleted.
	createdBridgeKey = "containerlab-bridge"
	// ovsUserKeyPrefix starts the external_ids key of each lab that uses a bridge, so that the
	// bridge stays until the last of these labs releases it.
	ovsUserKeyPrefix = "clab-u-"
)

// ovsUserKeyRe matches the external_ids key of a lab that uses a bridge, as printed by ovs-vsctl.
var ovsUserKeyRe = regexp.MustCompile(ovsUserKeyPrefix + `[0-9a-f]{16}=`)

// KindSpecificConfig is the ovs-bridge kind-specific config, set as keys on the node definition.
type KindSpecificConfig struct {
	// L2Transparency makes the bridge forward layer 2 control frames by setting
	// other_config:forward-bpdu on the bridge at deploy. The setting is bridge-wide and stays after
	// destroy. Defaults to true.
	L2Transparency bool `yaml:"l2-transparency" json:"l2-transparency"`
}

// SetDefaults implements clabnodes.KindSpecificConfigDefaulter.
func (c *KindSpecificConfig) SetDefaults() { c.L2Transparency = true }

var kindSpecificConfig clabnodes.KindSpecificConfigSpec[KindSpecificConfig]

// Register registers the node in the NodeRegistry.
func Register(r *clabnodes.NodeRegistry) {
	nrea := clabnodes.NewNodeRegistryEntryAttributes(nil, nil, nil).
		WithKindSpecificConfig(kindSpecificConfig)

	r.Register(kindNames, func() clabnodes.Node {
		return new(ovs)
	}, nrea)
}

type ovs struct {
	clabnodes.DefaultNode
}

// kindSpecificCfg returns the kind-specific config of the ovs-bridge node.
func (n *ovs) kindSpecificCfg() *KindSpecificConfig { return kindSpecificConfig.Of(n.Cfg) }

func (n *ovs) Init(cfg *clabtypes.NodeConfig, opts ...clabnodes.NodeOption) error {
	// Init DefaultNode
	n.DefaultNode = *clabnodes.NewDefaultNode(n)

	n.Cfg = cfg
	for _, o := range opts {
		o(n)
	}

	n.Cfg.IsRootNamespaceBased = true

	return nil
}

// CreatesBridge reports that the node creates its bridge when it does not exist, so the bridge
// does not have to exist when the links are verified.
func (*ovs) CreatesBridge() bool { return true }

// BridgeExists reports whether the Ovs bridge of the node exists.
func (n *ovs) BridgeExists(_ context.Context) (bool, error) {
	return ovsBridgeExists(n.Cfg.ShortName)
}

// CheckDeploymentConditions is a noop: the bridge is created on deploy when it does not exist.
func (*ovs) CheckDeploymentConditions(_ context.Context) error {
	return nil
}

func (n *ovs) Deploy(ctx context.Context, _ *clabnodes.DeployParams) error {
	lab := n.Cfg.Labels[clabconstants.Containerlab]
	if err := ensureBridge(ctx, n.Cfg.ShortName, lab); err != nil {
		return err
	}

	if n.kindSpecificCfg().L2Transparency {
		out, err := ovsVsctl("set", "Bridge", n.Cfg.ShortName, "other_config:forward-bpdu=true")
		if err != nil {
			return fmt.Errorf("set forward-bpdu on OVS bridge %q: %w (%s)",
				n.Cfg.ShortName, err, out)
		}
	}

	n.SetState(clabnodesstate.Deployed)
	return nil
}

func (*ovs) PullImage(_ context.Context) error             { return nil }
func (*ovs) GetImages(_ context.Context) map[string]string { return map[string]string{} }

func (n *ovs) Delete(ctx context.Context) error {
	c := goOvs.New(goOvs.Timeout(ovsTimeoutSeconds))

	for _, ep := range n.GetEndpoints() {
		// Under the hood, this is called with "--if-exists", so it will handle the case where it
		// doesn't exist for some reason.
		err := c.VSwitch.DeletePort(n.Cfg.ShortName, ep.GetIfaceName())
		if err == nil {
			err = n.removeEndpointPorts(ep.GetIfaceName())
		}
		if err != nil {
			log.FromContext(ctx).Errorf(
				"Could not remove OVS port %q from bridge %q: %v",
				ep.GetIfaceName(),
				n.Config().ShortName,
				err,
			)
		}
	}

	// One sweep for ports created before they were tagged. Per-endpoint deletion already
	// removes ports this version tagged at attach time.
	if err := n.removeMissingAutoPorts(ctx); err != nil {
		log.FromContext(ctx).Errorf(
			"Could not remove stale OVS ports from bridge %q: %v",
			n.Config().ShortName,
			err,
		)
	}

	return nil
}

// DeleteBridgePort removes the OVS port containerlab tagged for one topology interface. Untagged
// ports may belong to the operator, so only Delete removes a port by its name.
func (n *ovs) DeleteBridgePort(endpoint string) error {
	return n.removeEndpointPorts(endpoint)
}

func (*ovs) DeleteNetnsSymlink(context.Context) (err error) { return nil }

// UpdateConfigWithRuntimeInfo is a noop for bridges.
func (*ovs) UpdateConfigWithRuntimeInfo(_ context.Context) error { return nil }

// GetContainers is a noop for bridges.
func (*ovs) GetContainers(_ context.Context) ([]clabruntime.GenericContainer, error) {
	return nil, nil
}

// RunExec is noop for ovs kind.
func (n *ovs) RunExec(ctx context.Context, _ *clabexec.ExecCmd) (*clabexec.ExecResult, error) {
	log.FromContext(ctx).Warnf("Exec operation is not implemented for kind %q", n.Config().Kind)

	return nil, clabexec.ErrRunExecNotSupported
}

func (n *ovs) AddLinkToContainer(
	ctx context.Context,
	link netlink.Link,
	f func(ns.NetNS) error,
) error {
	// retrieve the namespace handle
	curNamespace, err := ns.GetCurrentNS()
	if err != nil {
		return err
	}

	// execute the given function
	err = curNamespace.Do(f)
	if err != nil {
		return err
	}

	// need to reread the link, due to the changed the function f might have applied to
	// the link. Usually it renames the link to its final name.
	link, err = netlink.LinkByIndex(link.Attrs().Index)
	if err != nil {
		return err
	}

	name := link.Attrs().Name
	logical := n.logicalEndpointName(link)
	args := []string{"--may-exist", "add-port", n.Cfg.ShortName, name}
	// A port named after the interface is reused by --may-exist and keeps its config. A random
	// netdev name needs a tag, so that a later attach or link removal can find the port. The full
	// stale-port sweep runs once from Delete, not on every attach.
	if logical != name {
		if err := n.removeEndpointPorts(logical); err != nil {
			return err
		}
		args = append(args,
			"--", "set", "Interface", name,
			"external_ids:"+ovsEndpointExtID+"="+ovsMapValue(logical),
		)
	}

	out, err := ovsVsctl(args...)
	if err != nil {
		return fmt.Errorf("add OVS port %q as %q: %w (%s)", name, logical, err, out)
	}

	return nil
}

func (m *ovs) GetLinkEndpointType() clablinks.LinkEndpointType {
	return clablinks.LinkEndpointTypeBridge
}

// logicalEndpointName is the topology interface name for link. When that name is not a valid
// Linux interface name, the netdev keeps a random clab-* name and the topology name is an altname.
func (n *ovs) logicalEndpointName(link netlink.Link) string {
	if link == nil {
		return ""
	}

	name := link.Attrs().Name
	alts := make(map[string]struct{}, len(link.Attrs().AltNames))
	for _, alt := range link.Attrs().AltNames {
		alts[alt] = struct{}{}
	}

	for _, ep := range n.GetEndpoints() {
		iface := ep.GetIfaceName()
		if iface == name {
			return iface
		}
		if _, ok := alts[clabutils.SanitizeInterfaceName(iface)]; ok {
			return iface
		}
	}

	return name
}

// removeEndpointPorts deletes the ports on this bridge tagged with the topology interface name.
func (n *ovs) removeEndpointPorts(endpoint string) error {
	if endpoint == "" || n.Cfg == nil || n.Cfg.ShortName == "" {
		return nil
	}

	c := goOvs.New(goOvs.Timeout(ovsTimeoutSeconds))

	names, err := ovsInterfaceNames(
		"external_ids:" + ovsEndpointExtID + "=" + ovsMapValue(endpoint),
	)
	if err != nil {
		return err
	}

	onBridge, err := bridgePortSet(c, n.Cfg.ShortName)
	if err != nil {
		return err
	}

	for _, name := range names {
		if _, ok := onBridge[name]; !ok {
			continue
		}
		if err := c.VSwitch.DeletePort(n.Cfg.ShortName, name); err != nil {
			return err
		}
	}

	return nil
}

// removeMissingAutoPorts deletes clab-* ports whose netdev is already gone. Deleting the container
// side of the veth removes the device and leaves the OVS port in place under that random name.
func (n *ovs) removeMissingAutoPorts(ctx context.Context) error {
	if n.Cfg == nil || n.Cfg.ShortName == "" {
		return nil
	}

	c := goOvs.New(goOvs.Timeout(ovsTimeoutSeconds))
	ports, err := c.VSwitch.ListPorts(n.Cfg.ShortName)
	if err != nil {
		return err
	}

	for _, port := range ports {
		if !clabAutoPort.MatchString(port) {
			continue
		}
		missing, err := ovsInterfaceDeviceMissing(port)
		if err != nil {
			return err
		}
		if !missing {
			continue
		}
		log.FromContext(ctx).Debugf(
			"Removing stale OVS port %q from bridge %q",
			port,
			n.Cfg.ShortName,
		)
		if err := c.VSwitch.DeletePort(n.Cfg.ShortName, port); err != nil {
			return err
		}
	}

	return nil
}

func bridgePortSet(c *goOvs.Client, bridge string) (map[string]struct{}, error) {
	ports, err := c.VSwitch.ListPorts(bridge)
	if err != nil {
		return nil, err
	}

	set := make(map[string]struct{}, len(ports))
	for _, port := range ports {
		set[port] = struct{}{}
	}

	return set, nil
}

func ovsVsctl(args ...string) ([]byte, error) {
	args = append([]string{fmt.Sprintf("--timeout=%d", ovsTimeoutSeconds)}, args...)

	return exec.Command("ovs-vsctl", args...).CombinedOutput()
}

func ovsInterfaceNames(condition string) ([]string, error) {
	out, err := ovsVsctl(
		"--format=csv",
		"--no-headings",
		"--data=bare",
		"--columns=name",
		"find",
		"Interface",
		condition,
	)
	if err != nil {
		return nil, fmt.Errorf("find OVS interfaces: %w (%s)", err, out)
	}

	text := strings.TrimSpace(string(out))
	if text == "" {
		return nil, nil
	}

	return strings.Split(text, "\n"), nil
}

func ovsInterfaceDeviceMissing(iface string) (bool, error) {
	out, err := ovsVsctl("--data=bare", "get", "Interface", iface, "error")
	if err != nil {
		// The port disappeared between ListPorts and this get. Nothing left to delete.
		if ovsRowMissing(string(out)) {
			return false, nil
		}
		return false, fmt.Errorf("get OVS interface %q error: %w (%s)", iface, err, out)
	}

	return ovsDeviceMissing(string(out)), nil
}

// ovsDeviceMissing reports whether an OVS interface error column says the netdev is gone.
// A live interface returns "[]".
func ovsDeviceMissing(errorColumn string) bool {
	errorColumn = strings.TrimSpace(errorColumn)

	return strings.Contains(errorColumn, "could not open network device")
}

func ovsRowMissing(output string) bool {
	return strings.Contains(strings.ToLower(output), "no row")
}

func ovsMapValue(value string) string {
	if value == "" {
		return `""`
	}
	for _, r := range value {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case strings.ContainsRune("-_.:@", r):
		default:
			return fmt.Sprintf("%q", value)
		}
	}

	return value
}

// ovsBridgeNames returns the names of the bridges in the Open vSwitch database.
func ovsBridgeNames() ([]string, error) {
	out, err := ovsVsctl("list-br")
	if err != nil {
		return nil, fmt.Errorf("list OVS bridges: %w (%s)", err, out)
	}

	return strings.Fields(string(out)), nil
}

func ovsBridgeExists(name string) (bool, error) {
	names, err := ovsBridgeNames()
	if err != nil {
		return false, err
	}

	return clabinternalslices.Contains(names, name), nil
}

// ovsUserKey returns the external_ids key that records lab as a user of the bridge name. The lab
// and the bridge are hashed so that any name yields a valid key.
func ovsUserKey(lab, name string) string {
	sum := sha1.Sum([]byte(lab + "\x00" + name))

	return ovsUserKeyPrefix + hex.EncodeToString(sum[:8])
}

// ovsBridgeExternalIDs returns the external_ids of the bridge name as printed by ovs-vsctl.
func ovsBridgeExternalIDs(name string) (string, error) {
	out, err := ovsVsctl("get", "Bridge", name, "external_ids")
	if err != nil {
		return "", fmt.Errorf("read external_ids of OVS bridge %q: %w (%s)", name, err, out)
	}

	return string(out), nil
}

// ensureBridge creates the bridge name when it does not exist, marks it as created by containerlab
// and records lab as a user of it. A bridge created outside of containerlab only gets the user.
func ensureBridge(ctx context.Context, name, lab string) error {
	return clabnodesbridge.WithBridgesLock(func() error {
		exists, err := ovsBridgeExists(name)
		if err != nil {
			return err
		}

		ids := []string{"external_ids:" + ovsUserKey(lab, name) + "=1"}
		if !exists {
			if out, err := ovsVsctl("add-br", name); err != nil {
				return fmt.Errorf("create OVS bridge %q: %w (%s)", name, err, out)
			}
			ids = append(ids, "external_ids:"+createdBridgeKey+"=true")
			log.FromContext(ctx).Info("Created OVS bridge", "name", name)
		}

		out, err := ovsVsctl(append([]string{"set", "Bridge", name}, ids...)...)
		if err != nil {
			return fmt.Errorf("record lab %q on OVS bridge %q: %w (%s)", lab, name, err, out)
		}

		return nil
	})
}

// ReleaseBridge removes lab from the users of the OVS bridge name. A bridge containerlab created is
// deleted once no other lab uses it and no port is attached to it.
func ReleaseBridge(ctx context.Context, name, lab string) error {
	return clabnodesbridge.WithBridgesLock(func() error {
		exists, err := ovsBridgeExists(name)
		if err != nil || !exists {
			return err
		}

		key := ovsUserKey(lab, name)
		if out, err := ovsVsctl("remove", "Bridge", name, "external_ids", key); err != nil {
			return fmt.Errorf("remove lab %q from OVS bridge %q: %w (%s)", lab, name, err, out)
		}

		ids, err := ovsBridgeExternalIDs(name)
		if err != nil {
			return err
		}
		if !strings.Contains(ids, createdBridgeKey+`="true"`) {
			return nil
		}
		if ovsUserKeyRe.MatchString(ids) {
			log.FromContext(ctx).Info("Keeping OVS bridge, other labs use it", "name", name)
			return nil
		}

		ports, err := ovsVsctl("list-ports", name)
		if err != nil {
			return fmt.Errorf("list ports of OVS bridge %q: %w (%s)", name, err, ports)
		}
		if strings.TrimSpace(string(ports)) != "" {
			log.FromContext(ctx).
				Info("Keeping OVS bridge, interfaces are attached to it", "name", name)
			return nil
		}

		if out, err := ovsVsctl("del-br", name); err != nil {
			return fmt.Errorf("delete OVS bridge %q: %w (%s)", name, err, out)
		}
		log.FromContext(ctx).Info("Deleted OVS bridge", "name", name)

		return nil
	})
}
