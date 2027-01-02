package links

import (
	"context"
	"fmt"
	"net"
	"strings"

	"github.com/charmbracelet/log"
	clabconstants "github.com/srl-labs/containerlab/constants"
	clabutils "github.com/srl-labs/containerlab/utils"
	"github.com/vishvananda/netlink"
)

const (
	// vxlan port is different from the default port number 4789
	// since 4789 may be filtered by the firewalls or clash with other overlay services.
	VxLANDefaultPort = 14789
)

// LinkVxlanRaw is the raw (string) representation of a vxlan link as defined in the topology file.
type LinkVxlanRaw struct {
	LinkCommonParams `            yaml:",inline"`
	Remote           string      `yaml:"remote"`
	VNI              int         `yaml:"vni"`
	Endpoint         EndpointRaw `yaml:"endpoint"`
	UdpPort          int         `yaml:"udp-port,omitempty"` // deprecated
	DstPort          int         `yaml:"dst-port,omitempty"`
	ParentInterface  string      `yaml:"parent-interface,omitempty"`
	SrcPort          int         `yaml:"src-port,omitempty"`

	// we use the same struct for vxlan and vxlan stitch, so we need to differentiate them in the
	// raw format
	LinkType LinkType `yaml:"-"`
}

func (lr *LinkVxlanRaw) Resolve(params *ResolveParams) (Link, error) {
	if !isInFilter(params, []*EndpointRaw{&lr.Endpoint}) {
		return nil, nil
	}

	switch lr.LinkType {
	case LinkTypeVxlan:
		return lr.resolveVxlan(params, false)

	case LinkTypeVxlanStitch:
		return lr.resolveStitchedVxlan(params)

	default:
		return nil, fmt.Errorf("unexpected LinkType %s for Vxlan based link", lr.LinkType)
	}
}

func (lr *LinkVxlanRaw) ResolveStitched(params *ResolveParams) (*VxlanStitched, error) {
	return lr.resolveStitchedVxlan(params)
}

// resolveStitchedVEthComponent creates the veth link and returns it, the endpoint that is
// supposed to be stitched is returned separately for further processing.
func (lr *LinkVxlanRaw) resolveStitchedVEthComponent(
	params *ResolveParams,
) (Link, Endpoint, error) {
	var err error

	// hostIface is the name of the host interface that will be created
	hostIface := clabutils.SanitizeInterfaceName(
		fmt.Sprintf("ve-%s_%s", lr.Endpoint.Node, lr.Endpoint.Iface),
	)

	// when tools vxlan create command is used, the hostIface is provided
	// by the user, otherwise it is generated
	if params.VxlanIfaceNameOverwrite != "" {
		hostIface = clabutils.SanitizeInterfaceName(params.VxlanIfaceNameOverwrite)
	}

	lhr := &LinkHostRaw{
		LinkCommonParams: lr.LinkCommonParams,
		HostInterface:    hostIface,
		Endpoint: &EndpointRaw{
			Node:  lr.Endpoint.Node,
			Iface: lr.Endpoint.Iface,
			MAC:   lr.Endpoint.MAC,
			IPv4:  lr.Endpoint.IPv4,
			IPv6:  lr.Endpoint.IPv6,
		},
	}

	hl, err := lhr.Resolve(params)
	if err != nil {
		return nil, nil, err
	}

	if hl == nil {
		return nil, nil, fmt.Errorf("failed to resolve host veth component for vxlan-stitch")
	}

	eps := hl.GetEndpoints()
	if len(eps) != 2 {
		return nil, nil, fmt.Errorf(
			"expected host veth component to resolve to 2 endpoints, got %d",
			len(eps),
		)
	}

	stitchEp, ok := endpointByInterfaceName(eps, hostIface)
	if !ok {
		return nil, nil, fmt.Errorf(
			"expected host veth component to include endpoint %q",
			hostIface,
		)
	}

	return hl, stitchEp, nil
}

func endpointByInterfaceName(endpoints []Endpoint, ifaceName string) (Endpoint, bool) {
	for _, ep := range endpoints {
		if ep != nil && ep.GetIfaceName() == ifaceName {
			return ep, true
		}
	}
	return nil, false
}

// resolveStitchedVxlan resolves the stitched raw vxlan link.
func (lr *LinkVxlanRaw) resolveStitchedVxlan(params *ResolveParams) (*VxlanStitched, error) {
	// prepare the vxlan struct
	vxlanLink, err := lr.resolveVxlan(params, true)
	if err != nil {
		return nil, err
	}

	// prepare the veth struct
	vethLink, stitchEp, err := lr.resolveStitchedVEthComponent(params)
	if err != nil {
		return nil, err
	}

	// return the stitched vxlan link
	vxlanStitchedLink := NewVxlanStitched(vxlanLink, vethLink, stitchEp)

	return vxlanStitchedLink, nil
}

func (lr *LinkVxlanRaw) resolveVxlan(params *ResolveParams, stitched bool) (*LinkVxlan, error) {
	var err error
	link := &LinkVxlan{
		LinkCommonParams: lr.LinkCommonParams,
	}

	// Normalize link vars to ensure JSON serialization compatibility
	link.Vars = normalizeVars(link.Vars)

	link.localEndpoint, err = lr.resolveLocalEndpoint(stitched, params, link)
	if err != nil {
		return nil, err
	}

	ip := net.ParseIP(lr.Remote)
	// if the returned ip is nil, an error occurred.
	// we consider, that we maybe have a textual hostname
	// e.g. dns name so we try to resolve the string next
	if ip == nil {
		ips, err := net.LookupIP(lr.Remote)
		if err != nil {
			return nil, err
		}

		// always use the first address
		if len(ips) == 0 {
			return nil, fmt.Errorf("unable to resolve %s", lr.Remote)
		}

		// prepare log message
		sb := strings.Builder{}
		for _, ip := range ips {
			sb.WriteString(", ")
			sb.WriteString(ip.String())
		}
		log.Debugf("looked up hostname %s, received IP addresses [%s]", lr.Remote, sb.String()[2:])
		ip = ips[0]
	}

	parentIf := lr.ParentInterface

	if parentIf == "" {
		r, err := clabutils.GetRouteForIP(ip)
		if err != nil {
			return nil, fmt.Errorf("failed to find a route to VxLAN remote address %s", ip.String())
		}

		parentIf = r.Interface.Name
	}

	// resolve remote endpoint
	link.remoteEndpoint = NewEndpointVxlan(params.Nodes["host"], link)
	link.remoteEndpoint.parentIface = parentIf
	// If the deprecated udp-port is used in the topology, copy it over to the dst-port
	if lr.UdpPort != 0 && lr.DstPort == 0 {
		lr.DstPort = lr.UdpPort
	}
	link.remoteEndpoint.dstPort = lr.DstPort
	link.remoteEndpoint.srcPort = lr.SrcPort
	if lr.DstPort == 0 {
		link.remoteEndpoint.dstPort = VxLANDefaultPort
	}
	link.remoteEndpoint.remote = ip
	link.remoteEndpoint.vni = lr.VNI
	// check if MAC-Addr is set in the raw vxlan link
	if lr.Endpoint.MAC == "" {
		// if it is not set generate a MAC
		link.remoteEndpoint.MAC, err = clabutils.GenMac(clabconstants.ClabOUI)
		if err != nil {
			return nil, err
		}
	} else {
		// if a MAC is set, parse and use it
		hwaddr, err := net.ParseMAC(lr.Endpoint.MAC)
		if err != nil {
			return nil, err
		}
		link.remoteEndpoint.MAC = hwaddr
	}

	return link, nil
}

func (lr *LinkVxlanRaw) resolveLocalEndpoint(
	stitched bool,
	params *ResolveParams,
	link *LinkVxlan,
) (Endpoint, error) {
	if stitched {
		// point the vxlan endpoint to the host system
		vxlanRawEp := lr.Endpoint
		vxlanRawEp.Iface = clabutils.SanitizeInterfaceName(
			fmt.Sprintf("vx-%s_%s", lr.Endpoint.Node, lr.Endpoint.Iface),
		)

		if params.VxlanIfaceNameOverwrite != "" {
			vxlanRawEp.Iface = clabutils.SanitizeInterfaceName(
				fmt.Sprintf("vx-%s", params.VxlanIfaceNameOverwrite),
			)
		}

		// in the stitched vxlan mode we create vxlan interface in the host node namespace
		vxlanRawEp.Node = "host"
		vxlanRawEp.MAC = ""

		// resolve local Endpoint
		return vxlanRawEp.Resolve(params, link)
	} else {
		// resolve local Endpoint
		return lr.Endpoint.Resolve(params, link)
	}
}

func (*LinkVxlanRaw) GetType() LinkType {
	return LinkTypeVxlan
}

type LinkVxlan struct {
	LinkCommonParams
	localEndpoint  Endpoint
	remoteEndpoint *EndpointVxlan
}

func (l *LinkVxlan) Deploy(ctx context.Context, _ Endpoint) error {
	err := l.deployVxlanInterface()
	if err != nil {
		return err
	}

	// retrieve the Link by name
	mvInterface, err := netlink.LinkByName(l.localEndpoint.GetRandIfaceName())
	if err != nil {
		return fmt.Errorf("failed to lookup %q: %v", l.localEndpoint.GetRandIfaceName(), err)
	}

	// add the link to the Node Namespace
	err = l.localEndpoint.GetNode().AddLinkToContainer(ctx, mvInterface,
		SetNameMACAndUpInterface(ctx, mvInterface, l.localEndpoint))
	return err
}

func (*LinkVxlan) PostDeploy(context.Context) error {
	return nil
}

// deployVxlanInterface internal function to create the vxlan interface in the host namespace.
func (l *LinkVxlan) deployVxlanInterface() error {
	// retrieve the parent interface netlink handle
	parentIface, err := netlink.LinkByName(l.remoteEndpoint.parentIface)
	if err != nil {
		return fmt.Errorf(
			"error looking up vxlan parent interface %s: %w",
			l.remoteEndpoint.parentIface,
			err,
		)
	}

	// create the Vxlan struct
	vxlanconf := netlink.Vxlan{
		LinkAttrs: netlink.LinkAttrs{
			Name:         l.localEndpoint.GetRandIfaceName(),
			TxQLen:       1000,
			HardwareAddr: l.remoteEndpoint.MAC,
		},
		VxlanId:      l.remoteEndpoint.vni,
		VtepDevIndex: parentIface.Attrs().Index,
		Group:        l.remoteEndpoint.remote,
		Learning:     true,
	}
	// set the destination UDP port
	if l.remoteEndpoint.dstPort != 0 {
		vxlanconf.Port = l.remoteEndpoint.dstPort
	}

	// set the source UDP port
	if l.remoteEndpoint.srcPort != 0 {
		vxlanconf.PortLow = l.remoteEndpoint.srcPort
		vxlanconf.PortHigh = l.remoteEndpoint.srcPort + 1
	}

	// define the MTU if defined in the input
	if l.MTU != 0 {
		vxlanconf.LinkAttrs.MTU = l.MTU
	}

	// add the link
	err = netlink.LinkAdd(&vxlanconf)
	if err != nil {
		return fmt.Errorf("error adding vxlan link %s: %w", l.localEndpoint.String(), err)
	}

	// fetch the mtu from the actual state for templated config generation
	if l.MTU == 0 {
		interf, err := netlink.LinkByName(l.localEndpoint.GetRandIfaceName())
		if err != nil {
			return fmt.Errorf(
				"error looking up local vxlan endpoint of %s : %w",
				l.localEndpoint.String(),
				err,
			)
		}
		l.MTU = interf.Attrs().MTU
	}

	return nil
}

func (l *LinkVxlan) Remove(ctx context.Context) error {
	if l.DeploymentState == LinkDeploymentStateRemoved {
		return nil
	}
	err := l.localEndpoint.Remove(ctx)
	if err != nil {
		log.FromContext(ctx).Debug(err)
	}
	l.DeploymentState = LinkDeploymentStateRemoved
	return nil
}

func (l *LinkVxlan) GetEndpoints() []Endpoint {
	return []Endpoint{l.localEndpoint, l.remoteEndpoint}
}

func (l *LinkVxlan) GetRuntimeEndpoints() []Endpoint {
	return []Endpoint{l.localEndpoint}
}

func (*LinkVxlan) GetType() LinkType {
	return LinkTypeVxlan
}

// VxlanParams are the tunnel parameters of a vxlan interface.
type VxlanParams struct {
	VNI     int
	Remote  net.IP
	DstPort int
	SrcPort int
}

// Equal reports whether p and other describe the same tunnel.
func (p VxlanParams) Equal(other VxlanParams) bool {
	return p.VNI == other.VNI &&
		p.Remote.Equal(other.Remote) &&
		p.DstPort == other.DstPort &&
		p.SrcPort == other.SrcPort
}

func vxlanParamsOf(vxlan *netlink.Vxlan) *VxlanParams {
	return &VxlanParams{
		VNI:     vxlan.VxlanId,
		Remote:  vxlan.Group,
		DstPort: vxlan.Port,
		SrcPort: vxlan.PortLow,
	}
}

// VxlanTunnel returns the endpoint that is the vxlan interface of a vxlan or
// vxlan-stitch link, and the tunnel parameters the link defines for it. The
// endpoint is nil for other links.
func VxlanTunnel(l Link) (Endpoint, VxlanParams) {
	var vxlan *LinkVxlan

	switch link := l.(type) {
	case *LinkVxlan:
		vxlan = link
	case *VxlanStitched:
		vxlan = link.vxlanLink
	}
	if vxlan == nil {
		return nil, VxlanParams{}
	}

	return vxlan.localEndpoint, VxlanParams{
		VNI:     vxlan.remoteEndpoint.vni,
		Remote:  vxlan.remoteEndpoint.remote,
		DstPort: vxlan.remoteEndpoint.dstPort,
		SrcPort: vxlan.remoteEndpoint.srcPort,
	}
}
