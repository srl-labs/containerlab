// Copyright 2020 Nokia
// Licensed under the BSD 3-Clause License.
// SPDX-License-Identifier: BSD-3-Clause

package ovs

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/csv"
	"encoding/hex"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"sort"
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
	// ovsLabExtID scopes generated ports to a lab, since labs on a shared bridge may use the
	// same topology interface name.
	ovsLabExtID = "containerlab-lab"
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
	// other_config:forward-bpdu on the bridge at deploy. The setting is bridge-wide: it also
	// applies to the ports containerlab does not attach, and it stays until the bridge is deleted.
	// When the key is not set, only the bridges containerlab created get the setting, and a bridge
	// created outside of containerlab is left as it is.
	L2Transparency *bool `yaml:"l2-transparency,omitempty" json:"l2-transparency,omitempty"`
}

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

// CheckDeploymentConditions verifies that Open vSwitch answers, so that a host without it fails
// before any node is deployed. The bridge itself is created on deploy when it does not exist.
func (n *ovs) CheckDeploymentConditions(_ context.Context) error {
	if _, err := ovsBridgeNames(); err != nil {
		return fmt.Errorf("ovs-bridge node %q needs Open vSwitch: %w", n.Cfg.ShortName, err)
	}

	return nil
}

func (n *ovs) Deploy(ctx context.Context, _ *clabnodes.DeployParams) error {
	lab := n.Cfg.Labels[clabconstants.Containerlab]
	created, err := ensureBridge(ctx, n.Cfg.ShortName, lab)
	if err != nil {
		return err
	}

	if err := n.setL2Transparency(ctx, created); err != nil {
		return err
	}

	n.SetState(clabnodesstate.Deployed)
	return nil
}

// setL2Transparency makes the bridge forward layer 2 control frames when l2-transparency is on.
// Without the key, that is the case for the bridges containerlab created only: the setting covers
// the whole bridge and stays on it, so a bridge created outside of containerlab gets it only when
// the key asks for it. created tells whether containerlab created the bridge.
func (n *ovs) setL2Transparency(ctx context.Context, created bool) error {
	name := n.Cfg.ShortName

	enabled := n.kindSpecificCfg().L2Transparency
	if enabled == nil {
		enabled = &created
	}
	if !*enabled {
		return nil
	}

	out, err := ovsVsctl("set", "Bridge", name, "other_config:forward-bpdu=true")
	if err != nil {
		return fmt.Errorf("set forward-bpdu on OVS bridge %q: %w (%s)", name, err, out)
	}
	log.FromContext(ctx).Debug("Enabled forwarding of layer 2 control frames", "bridge", name)

	return nil
}

func (*ovs) PullImage(_ context.Context) error             { return nil }
func (*ovs) GetImages(_ context.Context) map[string]string { return map[string]string{} }

func (n *ovs) Delete(ctx context.Context) error {
	if err := delPorts(n.Cfg.ShortName, n.endpointPortNames(ctx)); err != nil {
		log.FromContext(ctx).Errorf(
			"Could not remove the OVS ports of bridge %q: %v",
			n.Config().ShortName,
			err,
		)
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

// BridgePorts lists the ports of the bridge in a single call. The kernel attaches the ports of
// every Open vSwitch bridge to the datapath device, so the master of an interface does not tell
// which bridge it belongs to.
func (n *ovs) BridgePorts() ([]string, error) {
	out, err := ovsVsctl("list-ports", n.Cfg.ShortName)
	if err != nil {
		return nil, fmt.Errorf("list ports of OVS bridge %q: %w (%s)", n.Cfg.ShortName, err, out)
	}

	return strings.Fields(string(out)), nil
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
		args = append(args, "--", "set", "Interface", name)
		args = append(args, n.endpointExternalIDs(logical)...)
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

// endpointExternalIDs returns the OVS metadata that identifies a generated port. The lab marker
// prevents a shared bridge from merging ports of labs that use the same logical endpoint name.
func (n *ovs) endpointExternalIDs(endpoint string) []string {
	ids := []string{"external_ids:" + ovsEndpointExtID + "=" + ovsMapValue(endpoint)}
	if lab := n.OwnershipLab(); lab != "" {
		ids = append(ids, "external_ids:"+ovsLabExtID+"="+ovsMapValue(lab))
	}

	return ids
}

// removeEndpointPorts deletes this lab's ports on this bridge tagged with the topology interface
// name.
func (n *ovs) removeEndpointPorts(endpoint string) error {
	if endpoint == "" || n.Cfg == nil || n.Cfg.ShortName == "" {
		return nil
	}

	onBridge, err := bridgePortSet(goOvs.New(goOvs.Timeout(ovsTimeoutSeconds)), n.Cfg.ShortName)
	if err != nil {
		return err
	}

	ports, err := n.taggedEndpointPorts(endpoint, onBridge)
	if err != nil {
		return err
	}

	return delPorts(n.Cfg.ShortName, ports)
}

// taggedEndpointPorts returns this lab's ports in onBridge tagged with the topology interface
// name endpoint.
func (n *ovs) taggedEndpointPorts(endpoint string, onBridge map[string]struct{}) ([]string, error) {
	names, err := ovsInterfaceNames(n.endpointExternalIDs(endpoint)...)
	if err != nil {
		return nil, err
	}

	var ports []string
	for _, name := range names {
		if _, ok := onBridge[name]; ok {
			ports = append(ports, name)
		}
	}

	return ports, nil
}

// endpointPortNames returns the ports of the bridge that the endpoints of the node use: the port
// named after the topology interface, and the tagged port with a generated name when the
// topology interface name is not a valid Linux name, see AddLinkToContainer. A tagged port that
// can't be looked up is logged and left to the sweep of removeMissingAutoPorts.
func (n *ovs) endpointPortNames(ctx context.Context) []string {
	var (
		ports    []string
		onBridge map[string]struct{}
		listErr  error
	)
	for _, ep := range n.GetEndpoints() {
		endpoint := ep.GetIfaceName()
		if clablinks.IsValidInterfaceName(endpoint) {
			ports = append(ports, endpoint)
			continue
		}

		if onBridge == nil && listErr == nil {
			onBridge, listErr = bridgePortSet(
				goOvs.New(goOvs.Timeout(ovsTimeoutSeconds)),
				n.Cfg.ShortName,
			)
		}
		var tagged []string
		err := listErr
		if err == nil {
			tagged, err = n.taggedEndpointPorts(endpoint, onBridge)
		}
		if err != nil {
			log.FromContext(ctx).Errorf(
				"Could not find the OVS port of %q on bridge %q: %v",
				endpoint,
				n.Config().ShortName,
				err,
			)
			continue
		}
		ports = append(ports, tagged...)
	}

	return ports
}

// delPorts deletes the ports from the bridge in a single transaction. Ports that do not exist
// are skipped.
func delPorts(bridge string, ports []string) error {
	if bridge == "" || len(ports) == 0 {
		return nil
	}

	args := make([]string, 0, 5*len(ports))
	for i, port := range ports {
		if i > 0 {
			args = append(args, "--")
		}
		args = append(args, "--if-exists", "del-port", bridge, port)
	}

	if out, err := ovsVsctl(args...); err != nil {
		return fmt.Errorf(
			"delete ports %s of OVS bridge %q: %w (%s)",
			strings.Join(ports, ","), bridge, err, out,
		)
	}

	return nil
}

// removeMissingAutoPorts deletes clab-* ports whose netdev is already gone. Deleting the container
// side of the veth removes the device and leaves the OVS port in place under that random name.
func (n *ovs) removeMissingAutoPorts(ctx context.Context) error {
	if n.Cfg == nil || n.Cfg.ShortName == "" {
		return nil
	}

	return removeMissingAutoPorts(ctx, n.Cfg.ShortName)
}

func removeMissingAutoPorts(ctx context.Context, bridge string) error {
	ports, states, err := ovsBridgeState(bridge)
	if err != nil {
		return err
	}

	return removeMissingAutoPortsFromState(ctx, bridge, ports, states)
}

func removeMissingAutoPortsFromState(
	ctx context.Context,
	bridge string,
	ports map[string]struct{},
	states map[string]ovsInterfaceState,
) error {
	var stale []string
	for _, port := range sortedBridgePorts(ports) {
		state, exists := states[port]
		if !clabAutoPort.MatchString(port) || !exists || !state.deviceMissing {
			continue
		}
		log.FromContext(ctx).Debugf(
			"Removing stale OVS port %q from bridge %q",
			port,
			bridge,
		)
		stale = append(stale, port)
	}

	if err := delPorts(bridge, stale); err != nil {
		return err
	}
	for _, port := range stale {
		delete(ports, port)
	}

	return nil
}

// deleteGonePorts deletes the ports named after topology interfaces from the bridge once their
// network device is gone: deleting a veth pair from its other end deletes the device and leaves
// the port in the database. The kernel is asked for the device, as Open vSwitch reports a deleted
// device with a delay. A port with a device, and a port of a type that has no device of its name
// such as a tunnel, is left alone.
func deleteGonePorts(
	bridge string,
	recorded []string,
	ports map[string]struct{},
	states map[string]ovsInterfaceState,
) error {
	var gone []string
	for _, port := range recorded {
		if _, exists := ports[port]; !exists || port == "" {
			continue
		}

		if _, err := netlink.LinkByName(port); err == nil {
			continue
		} else if !errors.As(err, &netlink.LinkNotFoundError{}) {
			return fmt.Errorf("look up the network device of OVS port %q: %w", port, err)
		}

		state, exists := states[port]
		if !exists {
			continue
		}
		// the type of a port with a network device of its name is system, or not set
		if state.kind != "" && state.kind != "system" {
			continue
		}
		gone = append(gone, port)
	}

	if err := delPorts(bridge, gone); err != nil {
		return err
	}
	for _, port := range gone {
		delete(ports, port)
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

func ovsInterfaceNames(conditions ...string) ([]string, error) {
	args := []string{
		"--format=csv",
		"--no-headings",
		"--data=bare",
		"--columns=name",
		"find",
		"Interface",
	}
	args = append(args, conditions...)
	out, err := ovsVsctl(args...)
	if err != nil {
		return nil, fmt.Errorf("find OVS interfaces: %w (%s)", err, out)
	}

	text := strings.TrimSpace(string(out))
	if text == "" {
		return nil, nil
	}

	return strings.Split(text, "\n"), nil
}

// ovsInterfaceState is the interface information bridge cleanup needs, read in one OVSDB call.
type ovsInterfaceState struct {
	deviceMissing bool
	kind          string
}

func ovsInterfaceStates() (map[string]ovsInterfaceState, error) {
	out, err := ovsVsctl(
		"--format=csv",
		"--no-headings",
		"--data=bare",
		"--columns=name,error,type",
		"list",
		"Interface",
	)
	if err != nil {
		return nil, fmt.Errorf("list OVS interfaces: %w (%s)", err, out)
	}

	reader := csv.NewReader(bytes.NewReader(out))
	reader.FieldsPerRecord = 3
	records, err := reader.ReadAll()
	if err != nil {
		return nil, fmt.Errorf("parse OVS interface list: %w", err)
	}

	states := make(map[string]ovsInterfaceState, len(records))
	for _, record := range records {
		states[record[0]] = ovsInterfaceState{
			deviceMissing: ovsDeviceMissing(record[1]),
			kind:          record[2],
		}
	}

	return states, nil
}

// ovsBridgeState lists the bridge ports and reads all interface metadata needed to clean them up.
func ovsBridgeState(bridge string) (
	map[string]struct{},
	map[string]ovsInterfaceState,
	error,
) {
	c := goOvs.New(goOvs.Timeout(ovsTimeoutSeconds))
	ports, err := bridgePortSet(c, bridge)
	if err != nil {
		return nil, nil, err
	}
	states, err := ovsInterfaceStates()
	if err != nil {
		return nil, nil, err
	}

	return ports, states, nil
}

func sortedBridgePorts(ports map[string]struct{}) []string {
	names := make([]string, 0, len(ports))
	for port := range ports {
		names = append(names, port)
	}
	sort.Strings(names)

	return names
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

// ovsBridgeCreatedByContainerlab reports whether the bridge name carries the mark of the bridges
// containerlab created.
func ovsBridgeCreatedByContainerlab(name string) (bool, error) {
	ids, err := ovsBridgeExternalIDs(name)
	if err != nil {
		return false, err
	}

	return strings.Contains(ids, createdBridgeKey+`="true"`), nil
}

// ensureBridge creates the bridge name when it does not exist and marks it as created by
// containerlab. It records lab as a user of the bridges containerlab created; a bridge created
// outside of containerlab is left as it is. It reports whether containerlab created the bridge.
func ensureBridge(ctx context.Context, name, lab string) (created bool, err error) {
	err = clabnodesbridge.WithBridgesLock(func() error {
		exists, err := ovsBridgeExists(name)
		if err != nil {
			return err
		}

		if exists {
			created, err = ovsBridgeCreatedByContainerlab(name)
			if err != nil || !created {
				return err
			}
		} else {
			// the mark is set with the bridge, so that no bridge is left without it
			out, err := ovsVsctl(
				"add-br", name,
				"--", "set", "Bridge", name, "external_ids:"+createdBridgeKey+"=true",
			)
			if err != nil {
				return fmt.Errorf("create OVS bridge %q: %w (%s)", name, err, out)
			}
			log.FromContext(ctx).Info("Created OVS bridge", "name", name)
			created = true
		}

		out, err := ovsVsctl("set", "Bridge", name,
			"external_ids:"+ovsUserKey(lab, name)+"=1")
		if err != nil {
			return fmt.Errorf("record lab %q on OVS bridge %q: %w (%s)", lab, name, err, out)
		}

		return nil
	})

	return created, err
}

// ovsAttachedPorts returns the ports of the bridge name whose network device exists. The port of
// a device that is gone, such as the bridge end of a veth pair deleted from its other end, stays
// in the database until it is deleted.
func ovsAttachedPorts(name string) ([]string, error) {
	ports, states, err := ovsBridgeState(name)
	if err != nil {
		return nil, err
	}

	return attachedOVSPorts(ports, states), nil
}

func attachedOVSPorts(
	ports map[string]struct{},
	states map[string]ovsInterfaceState,
) []string {
	var attached []string
	for _, port := range sortedBridgePorts(ports) {
		if !states[port].deviceMissing {
			attached = append(attached, port)
		}
	}

	return attached
}

// ReleaseBridge removes lab from the users of the OVS bridge name, when the bridge node of the lab
// is deleted. The ports that the links of the node left in the database are deleted first, as
// Delete does for a node of the topology: those named after the interfaces in ports, which the lab
// deployed for the node, and those with a generated name, once their network device is gone. A
// bridge containerlab created is deleted once no other lab uses it and no port with a network
// device is attached to it. A port without one, such as the port a removed link leaves behind to
// keep its settings, does not keep the bridge.
func ReleaseBridge(ctx context.Context, name, lab string, ports []string) error {
	return clabnodesbridge.WithBridgesLock(func() error {
		exists, err := ovsBridgeExists(name)
		if err != nil || !exists {
			return err
		}

		onBridge, states, err := ovsBridgeState(name)
		if err != nil {
			return err
		}
		if err := deleteGonePorts(name, ports, onBridge, states); err != nil {
			return err
		}
		if err := removeMissingAutoPortsFromState(ctx, name, onBridge, states); err != nil {
			return err
		}

		created, err := ovsBridgeCreatedByContainerlab(name)
		if err != nil || !created {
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
		if ovsUserKeyRe.MatchString(ids) {
			log.FromContext(ctx).Info("Keeping OVS bridge, other labs use it", "name", name)
			return nil
		}

		attached := attachedOVSPorts(onBridge, states)
		if len(attached) > 0 {
			log.FromContext(ctx).Info(
				"Keeping OVS bridge, interfaces are attached to it",
				"name", name,
				"interfaces", strings.Join(attached, ","),
			)
			return nil
		}

		if out, err := ovsVsctl("del-br", name); err != nil {
			return fmt.Errorf("delete OVS bridge %q: %w (%s)", name, err, out)
		}
		log.FromContext(ctx).Info("Deleted OVS bridge", "name", name)

		return nil
	})
}
