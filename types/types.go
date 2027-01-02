// Copyright 2020 Nokia
// Licensed under the BSD 3-Clause License.
// SPDX-License-Identifier: BSD-3-Clause

package types

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/charmbracelet/log"
	"github.com/docker/go-connections/nat"
	"gopkg.in/yaml.v2"
)

type Signal string

const (
	SIGTERM   Signal = "SIGTERM"
	SIGINT    Signal = "SIGINT"
	SIGKILL   Signal = "SIGKILL"
	SIGRTMIN3 Signal = "SIGRTMIN+3"
)

// Link is a struct that contains the information of a link between 2 containers.
type Link struct {
	A      *Endpoint
	B      *Endpoint
	MTU    int
	Labels map[string]string
	Vars   map[string]any
}

func (link *Link) String() string {
	return fmt.Sprintf("link [%s:%s, %s:%s]", link.A.Node.ShortName,
		link.A.EndpointName, link.B.Node.ShortName, link.B.EndpointName)
}

// Endpoint is a struct that contains information of a link endpoint.
type Endpoint struct {
	Node *NodeConfig
	// e1-x, eth, etc
	EndpointName string
	// mac address
	MAC string
}

// String returns a string representation of the endpoint.
func (e *Endpoint) String() string {
	return fmt.Sprintf("%s:%s", e.Node.ShortName, e.EndpointName)
}

// MgmtNet struct defines the management network options.
type MgmtNet struct {
	// container runtime network name
	Network string `json:"network,omitempty" yaml:"network,omitempty"`
	Bridge  string `json:"bridge,omitempty"  yaml:"bridge,omitempty"`

	// linux bridge backing the runtime network
	IPv4Subnet string `json:"ipv4-subnet,omitempty" yaml:"ipv4-subnet,omitempty"`
	IPv4Gw     string `json:"ipv4-gw,omitempty"     yaml:"ipv4-gw,omitempty"`
	IPv4Range  string `json:"ipv4-range,omitempty"  yaml:"ipv4-range,omitempty"`
	IPv6Subnet string `json:"ipv6-subnet,omitempty" yaml:"ipv6-subnet,omitempty"`
	IPv6Gw     string `json:"ipv6-gw,omitempty"     yaml:"ipv6-gw,omitempty"`
	IPv6Range  string `json:"ipv6-range,omitempty"  yaml:"ipv6-range,omitempty"`
	MTU        int    `json:"mtu,omitempty"         yaml:"mtu,omitempty"`

	ExternalAccess *bool `json:"external-access,omitempty" yaml:"external-access,omitempty"`
	SkipWhenUnused bool  `json:"skip-when-unused,omitempty" yaml:"skip-when-unused,omitempty"`

	DriverOpts map[string]string `json:"driver-opts,omitempty" yaml:"driver-opts,omitempty"`

	Driver MgmtDriver `json:"driver,omitempty" yaml:"driver,omitempty"`

	IPAM MgmtIPAM `json:"ipam,omitempty" yaml:"ipam,omitempty"`

	// Macvlan specific options.
	MacvlanParent string           `json:"macvlan-parent,omitempty" yaml:"macvlan-parent,omitempty"`
	MacvlanMode   string           `json:"macvlan-mode,omitempty" yaml:"macvlan-mode,omitempty"`
	MacvlanAux    *bool            `json:"macvlan-aux,omitempty" yaml:"macvlan-aux,omitempty"`
	Tailscale     *TailscaleConfig `json:"tailscale,omitempty" yaml:"tailscale,omitempty"`
}

type TailscaleConfig struct {
	AuthKey  string `json:"-" yaml:"auth-key,omitempty"`
	AuthMode string `json:"auth-mode,omitempty" yaml:"auth-mode,omitempty"`
}

func (t *TailscaleConfig) Proxy() bool {
	return t != nil && strings.EqualFold(strings.TrimSpace(t.AuthMode), "sso")
}

type TailscalePort struct {
	Listen uint16
	Dest   uint16
}

// Interface compliance.
var _ yaml.Unmarshaler = &MgmtNet{}

// UnmarshalYAML is a custom unmarshaller for MgmtNet that allows to map old attributes to new ones.
func (m *MgmtNet) UnmarshalYAML(unmarshal func(any) error) error {
	// define an alias type to avoid recursion during unmarshaling
	type MgmtNetAlias MgmtNet

	type MgmtNetWithDeprecatedFields struct {
		MgmtNetAlias         `yaml:",inline"`
		DeprecatedIPv4Subnet string `json:"ipv4_subnet,omitempty" yaml:"ipv4_subnet,omitempty"`
		DeprecatedIPv6Subnet string `json:"ipv6_subnet,omitempty" yaml:"ipv6_subnet,omitempty"`
	}

	mn := &MgmtNetWithDeprecatedFields{}

	mn.MgmtNetAlias = MgmtNetAlias(*m)
	if err := unmarshal(mn); err != nil {
		return err
	}

	// process deprecated fields and use their values for new fields if new fields are not set
	if mn.DeprecatedIPv4Subnet != "" && mn.IPv4Subnet == "" {
		log.Warnf(
			"Attribute \"ipv4_subnet\" is deprecated and will be removed " +
				"in the future. Change it to \"ipv4-subnet\"",
		)

		mn.IPv4Subnet = mn.DeprecatedIPv4Subnet
	}

	// map old to new if old defined but new not
	if mn.DeprecatedIPv6Subnet != "" && mn.IPv6Subnet == "" {
		log.Warnf(
			"Attribute \"ipv6_subnet\" is deprecated and will be removed " +
				"in the future. Change it to \"ipv6-subnet\"",
		)

		mn.IPv6Subnet = mn.DeprecatedIPv6Subnet
	}

	*m = MgmtNet(mn.MgmtNetAlias)

	return nil
}

type MgmtNetworks []*MgmtNet

// UnmarshalYAML decodes a single mapping or a sequence of management networks.
func (m *MgmtNetworks) UnmarshalYAML(unmarshal func(any) error) error {
	var raw any
	if err := unmarshal(&raw); err != nil {
		return err
	}

	if _, isList := raw.([]any); isList {
		var list []*MgmtNet
		if err := unmarshal(&list); err != nil {
			return err
		}
		*m = list
		return nil
	}

	single := new(MgmtNet)
	if err := unmarshal(single); err != nil {
		return err
	}
	*m = MgmtNetworks{single}

	return nil
}

// MarshalYAML encodes a single network as a mapping and several networks as a sequence.
func (m MgmtNetworks) MarshalYAML() (any, error) {
	if len(m) == 1 {
		return m[0], nil
	}
	return []*MgmtNet(m), nil
}

// MarshalJSON encodes a single network as an object and several networks as an array,
// matching the topology file form.
func (m MgmtNetworks) MarshalJSON() ([]byte, error) {
	if len(m) == 1 {
		return json.Marshal(m[0])
	}
	return json.Marshal([]*MgmtNet(m))
}

// NodeConfig contains information of a container element.
type NodeConfig struct {
	// name of the Node inside topology YAML
	ShortName string `json:"shortname,omitempty"`
	// containerlab-prefixed unique container name
	LongName string `json:"longname,omitempty"`
	// Hostname is the runtime hostname. An empty value falls back to ShortName.
	Hostname string `json:"hostname,omitempty"`
	Fqdn     string `json:"fqdn,omitempty"`
	// LabDir is a directory related to the node, it contains config items and/or other persistent
	// state
	LabDir string `json:"labdir,omitempty"`
	Index  int    `json:"index,omitempty"`
	Group  string `json:"group,omitempty"`
	Kind   string `json:"kind,omitempty"`
	// path to config template file that is used for startup config generation
	StartupConfig string `json:"startup-config,omitempty"`
	// optional delay (in seconds) to wait before creating this node
	StartupDelay uint `json:"startup-delay,omitempty"`
	// when set to true will enforce the use of startup-config, even when config is present in the
	// lab directory
	EnforceStartupConfig bool `json:"enforce-startup-config,omitempty"`
	// when set to true will prevent creation of a startup-config, for auto-provisioning testing
	// (ZTP)
	SuppressStartupConfig bool `json:"suppress-startup-config,omitempty"`
	// when set to true will auto-remove a stopped/failed container
	AutoRemove    bool   `json:"auto-remove,omitempty"`
	RestartPolicy string `json:"restart-policy,omitempty"`
	// user-provided override for how `containerlab apply` handles dataplane link
	// changes for this node: live, restart or recreate. Empty means the kind decides.
	LinkApplyMode LinkApplyMode `json:"link-apply-mode,omitempty"`
	// path to config file that is actually mounted to the container and is a result of templation
	ResStartupConfig string            `json:"startup-config-abs-path,omitempty"`
	Config           *ConfigDispatcher `json:"config,omitempty"`
	NodeType         string            `json:"type,omitempty"`
	Position         string            `json:"position,omitempty"`
	License          string            `json:"license,omitempty"`
	Image            string            `json:"image,omitempty"`
	ImagePullPolicy  PullPolicyValue   `json:"image-pull-policy,omitempty"`
	Sysctls          map[string]string `json:"sysctls,omitempty"`
	User             string            `json:"user,omitempty"`
	Entrypoint       string            `json:"entrypoint,omitempty"`
	Cmd              string            `json:"cmd,omitempty"`
	// Exec is a list of commands to execute inside the container backing the node.
	Exec []string          `json:"exec,omitempty"`
	Env  map[string]string `json:"env,omitempty"`
	// TopologyEnv holds the env vars (key=value) the startup config templates are expanded
	// with; nil means the process environment. It is not serialized.
	TopologyEnv []string `json:"-" yaml:"-"`
	// Bind mounts strings (src:dest:options).
	Binds []string `json:"binds,omitempty"`
	// Volume mounts strings (name:dest:options).
	Volumes []string `json:"volumes,omitempty"`
	// Devices to map in the container
	Devices []string `json:"devices,omitempty"`
	// Capabilities required by the container (if not run in privileged mode)
	CapAdd []string `json:"cap-add,omitempty"`
	// Run the container in privileged mode.
	Privileged bool `json:"privileged,omitempty"`
	// Cgroup namespace mode for the container.
	CgroupnsMode string `json:"cgroupns-mode,omitempty"`
	// Parent cgroup for the container.
	CgroupParent string `json:"cgroup-parent,omitempty"`
	// PID namespace mode for the container.
	PidMode string `json:"pidmode,omitempty"`
	// Tmpfs mounts to add to the container, keyed by destination path.
	Tmpfs map[string]string `json:"tmpfs,omitempty"`
	// Security options to apply to the container runtime.
	SecurityOpts []string `json:"security-opts,omitempty"`
	// Size of the shared memory allocated to the container
	ShmSize string `json:"shm-size,omitempty"`
	// PortBindings define the bindings between the container ports and host ports
	PortBindings nat.PortMap `json:"portbindings,omitempty"`
	// ResultingPortBindings is a list of port bindings that are actually applied to the container
	ResultingPortBindings []*GenericPortBinding `json:"port-bindings,omitempty"`
	// PortSet define the ports that should be exposed on a container
	PortSet nat.PortSet `json:"portset,omitempty"`
	// TailscalePorts are Serve mappings taken from ports: entries with a /ts suffix.
	TailscalePorts []TailscalePort `json:"-"`
	// NetworkMode defines container networking mode.
	// If set to `host` the host networking will be used for this node, else bridged network
	NetworkMode string `json:"networkmode,omitempty"`
	// MgmtNet is the name of the docker network this node is connected to with its first interface
	MgmtNet string `json:"mgmt-net,omitempty"`
	// MgmtIntf can be used to be rendered by the default node template
	MgmtIntf             string `json:"mgmt-intf,omitempty"`
	MgmtIPv4Address      string `json:"mgmt-ipv4-address,omitempty"`
	MgmtIPv4PrefixLength int    `json:"mgmt-ipv4-prefix-length,omitempty"`
	MgmtIPv6Address      string `json:"mgmt-ipv6-address,omitempty"`
	MgmtIPv6PrefixLength int    `json:"mgmt-ipv6-prefix-length,omitempty"`
	MgmtIPv4Gateway      string `json:"mgmt-ipv4-gateway,omitempty"`
	MgmtIPv6Gateway      string `json:"mgmt-ipv6-gateway,omitempty"`
	// Auto flags distinguish IPAM allocations from addresses explicitly requested in the topology.
	MgmtIPv4AddressAuto bool   `json:"-" yaml:"-"`
	MgmtIPv6AddressAuto bool   `json:"-" yaml:"-"`
	MacAddress          string `json:"mac-address,omitempty"`
	ContainerID         string `json:"containerid,omitempty"`
	TLSCert             string `json:"tls-cert,omitempty"`
	TLSKey              string `json:"-"` // Do not marshal into JSON - highly sensitive data
	TLSAnchor           string `json:"tls-anchor,omitempty"`
	// TLS Certificate configuration
	Certificate *CertificateConfig
	// Healthcheck configuration parameters
	Healthcheck *HealthcheckConfig
	// Network aliases
	Aliases []string `json:"aliases,omitempty"`
	// Extra /etc/hosts entries for all nodes.
	ExtraHosts []string          `json:"extra-hosts,omitempty"`
	Labels     map[string]string `json:"labels,omitempty"` // container labels
	// Configured container runtime
	Runtime string `json:"runtime,omitempty"`
	// Resource limits
	CPU    float64 `json:"cpu,omitempty"`
	CPUSet string  `json:"cpuset,omitempty"`
	Memory string  `json:"memory,omitempty"`

	// Credentials for SSH/NETCONF/GNMI/etc. Populated from the topology file
	// (defaults/kinds/nodes), falling back to the kind's hardcoded default when not set.
	Credentials NodeCredentials `json:"credentials,omitempty" yaml:"credentials,omitempty"`
	Stages      *Stages         `json:"stages,omitempty"`
	DNS         *DNSConfig      `json:"dns,omitempty"`
	// Kind parameters
	//
	// IsRootNamespaceBased flag indicates that a certain nodes network
	// namespace (usually based on the kind) is the root network namespace
	IsRootNamespaceBased bool
	// SkipUniquenessCheck prevents the pre-deploy uniqueness check, where
	// we check, that the given node name is not already present on the host.
	// Introduced to prevent the check from running with ext-containers, since
	// they should be present by definition.
	SkipUniquenessCheck bool
	// KindSpecificConfig is the kind-specific config, decoded from the topology into the kind's
	// registered config type (see nodes.KindSpecificConfigSpec). Nil for kinds without a
	// kind-specific config.
	KindSpecificConfig any `json:"kind-specific-config,omitempty"`
}

// GetHostname returns the configured runtime hostname or the topology node name.
func (n *NodeConfig) GetHostname() string {
	if n.Hostname != "" {
		return n.Hostname
	}

	return n.ShortName
}

// LabContainerName returns the long container name of a node in the same lab as n. Only the end of
// LongName is the short name, as the lab name can contain the same text.
func (n *NodeConfig) LabContainerName(shortName string) string {
	return strings.TrimSuffix(n.LongName, n.ShortName) + shortName
}

// whether a node should participate in IPAM or not.
func (n *NodeConfig) ManagementIPAMEligible() bool {
	if n.IsRootNamespaceBased || n.SkipUniquenessCheck {
		return false
	}
	if n.NetworkMode == "host" || n.NetworkMode == "none" {
		return false
	}
	return !strings.HasPrefix(n.NetworkMode, "container:")
}

type GenericFilter struct {
	// defined by now "label" / "name" [then only Match is required]
	FilterType string
	// defines e.g. the label name for FilterType "label"
	Field string
	// = | != | exists
	Operator string
	// match value
	Match string
}

// ConfigDispatcher represents the config of a configuration machine
// that is responsible to execute configuration commands on the nodes
// after they started.
type ConfigDispatcher struct {
	Vars map[string]any `yaml:"vars,omitempty"`
}

func (cd *ConfigDispatcher) GetVars() map[string]any {
	if cd == nil {
		return nil
	}

	return cd.Vars
}

// ContainerDetails contains information that is commonly outputted to tables or graphs.
type ContainerDetails struct {
	LabName     string `json:"lab_name,omitempty"`
	LabPath     string `json:"labPath,omitempty"`
	AbsLabPath  string `json:"absLabPath,omitempty"`
	Name        string `json:"name,omitempty"`
	ContainerID string `json:"container_id,omitempty"`
	Image       string `json:"image,omitempty"`
	Kind        string `json:"kind,omitempty"`
	Group       string `json:"group,omitempty"`
	State       string `json:"state,omitempty"`
	// Status is the container's status, such as "Up"/"Exited"
	// and if health is available it shows "(healthy)" or "(unhealthy)" instead.
	Status      string                `json:"status,omitempty"`
	IPv4Address string                `json:"ipv4_address,omitempty"`
	IPv6Address string                `json:"ipv6_address,omitempty"`
	Ports       []*GenericPortBinding `json:"ports,omitempty"`
	Owner       string                `json:"owner,omitempty"`
	// Netns is where the network namespace of the container comes from: the container or the
	// path it joins, its own name when other containers join it, "host" or "none". It is only
	// set for the wide output and is empty when the container has a network namespace of its
	// own that no other container joins.
	Netns string `json:"netns,omitempty"`
	// LabRuntimeWorkload is set for nodes a lab runtime (c9s) runs. Its fields are inlined,
	// so local runtime output is unchanged.
	*LabRuntimeWorkload
}

// LabRuntimeWorkload locates the Kubernetes workload a lab runtime runs a node in.
type LabRuntimeWorkload struct {
	// Namespace is the Kubernetes namespace of the lab.
	Namespace string `json:"namespace,omitempty"`
	// Pod is the pod that runs the node.
	Pod string `json:"pod,omitempty"`
	// Container is the node's primary device container in the pod.
	Container string `json:"container,omitempty"`
	// NodeUID is the UID of the clabernetes Node resource.
	NodeUID string `json:"node_uid,omitempty"`
	// ExposedPorts are the node ports published through the node's Service.
	ExposedPorts []ExposedPort `json:"exposed_ports,omitempty"`
	// LoadBalancerAddress is the address of the LoadBalancer Service that exposes the node.
	LoadBalancerAddress string `json:"load_balancer_address,omitempty"`
}

// ExposedPort is a node port a lab runtime publishes through a Service.
type ExposedPort struct {
	// Port is the port the node listens on.
	Port int `json:"port"`
	// ExposePort is the Service port that publishes Port.
	ExposePort int `json:"expose_port"`
	// Protocol is "tcp" or "udp".
	Protocol string `json:"protocol"`
}

// ContainerInterfaceDetails contains information about a specific container's network interfaces.
type ContainerInterfaceDetails struct {
	InterfaceName  string `json:"name"`
	InterfaceAlias string `json:"alias"`
	InterfaceMAC   string `json:"mac"`
	InterfaceIndex int    `json:"ifindex"`
	InterfaceMTU   int    `json:"mtu"`
	InterfaceType  string `json:"type"`
	InterfaceState string `json:"state"`
}

// ContainerInterfaces contains information about a container's network interfaces.
type ContainerInterfaces struct {
	ContainerName string                       `json:"name"`
	Interfaces    []*ContainerInterfaceDetails `json:"interfaces"`
}

// GenericPortBinding represents a port binding.
type GenericPortBinding struct {
	HostIP        string `json:"host_ip,omitempty"`
	HostPort      int    `json:"host_port,omitempty"`
	ContainerPort int    `json:"port,omitempty"`
	Protocol      string `json:"protocol,omitempty"`
}

func (p *GenericPortBinding) String() string {
	var result string

	if strings.Contains(p.HostIP, ":") {
		result = fmt.Sprintf("[%s]", p.HostIP)
	} else {
		result = p.HostIP
	}

	result += fmt.Sprintf(":%d/%s -> %d", p.HostPort, p.Protocol, p.ContainerPort)

	return result
}

type LabData struct {
	Containers []ContainerDetails `json:"containers"`
}

// DNSConfig represents DNS configuration options a node has.
type DNSConfig struct {
	// DNS servers
	Servers []string `yaml:"servers,omitempty"`
	// DNS options
	Options []string `yaml:"options,omitempty"`
	// DNS Search Domains
	Search []string `yaml:"search,omitempty"`
}

// CertificateConfig represents TLS parameters set for a node.
type CertificateConfig struct {
	// default false value indicates that the node does not use TLS
	Issue *bool `yaml:"issue,omitempty"`
	// KeySize is the size of the key in bits. For the ecdsa algorithm it selects
	// the curve: 256 (P-256, the default), 384 (P-384) or 521 (P-521)
	KeySize int `yaml:"key-size,omitempty"`
	// KeyAlgorithm is the private key algorithm, rsa (default) or ecdsa
	KeyAlgorithm string `yaml:"key-algorithm,omitempty"`
	// ValidityDuration is the duration of the certificate validity
	ValidityDuration time.Duration `yaml:"validity-duration"`
	// list of subject Alternative Names (SAN) to be added to the node's certificate
	SANs []string `yaml:"sans,omitempty"`
}

// Merge merges the given CertificateConfig into the current one.
func (c *CertificateConfig) Merge(x *CertificateConfig) *CertificateConfig {
	if x == nil {
		return c
	}

	if x.ValidityDuration > 0 {
		c.ValidityDuration = x.ValidityDuration
	}

	if x.Issue != nil {
		c.Issue = x.Issue
	}

	if x.KeySize > 0 {
		c.KeySize = x.KeySize
	}

	if x.KeyAlgorithm != "" {
		c.KeyAlgorithm = x.KeyAlgorithm
	}

	if len(x.SANs) > 0 {
		c.SANs = x.SANs
	}

	return c
}

// PullPolicyValue represents Image pull policy values.
type PullPolicyValue string

const (
	PullPolicyAlways       PullPolicyValue = "Always"
	PullPolicyNever        PullPolicyValue = "Never"
	PullPolicyIfNotPresent PullPolicyValue = "IfNotPresent"
)

// ParsePullPolicyValue parses the given string and tries to map it to
// a valid PullPolicyValue. Defaults to PullPolicyIfNotPresent.
func ParsePullPolicyValue(s string) PullPolicyValue {
	// remove whitespace and convert to lower
	switch strings.TrimSpace(strings.ToLower(s)) {
	case "always":
		return PullPolicyAlways
	case "never":
		return PullPolicyNever
	case "ifnotpresent":
		return PullPolicyIfNotPresent
	}

	// default to IfNotPresent
	return PullPolicyIfNotPresent
}

// HealthcheckConfig represents healthcheck parameters set for a container.
type HealthcheckConfig struct {
	// Test is the command to run to check the health of the container
	Test []string `yaml:"test,omitempty"`
	// Interval is the time to wait between checks in seconds
	Interval int `yaml:"interval,omitempty"`
	// Timeout is the time in seconds to wait before considering the check to have hung
	Timeout int `yaml:"timeout,omitempty"`
	// Retries is the number of consecutive failures needed to consider a container as unhealthy
	Retries int `yaml:"retries,omitempty"`
	// StartPeriod is the time to wait for the container to initialize
	// before starting health-retries countdown in seconds
	StartPeriod int `yaml:"start-period,omitempty"`
}

// GetIntervalDuration returns the interval as time.Duration.
func (h *HealthcheckConfig) GetIntervalDuration() time.Duration {
	return time.Duration(h.Interval) * time.Second
}

// GetTimeoutDuration returns the timeout as time.Duration.
func (h *HealthcheckConfig) GetTimeoutDuration() time.Duration {
	return time.Duration(h.Timeout) * time.Second
}

// GetStartPeriodDuration returns the start period as time.Duration.
func (h *HealthcheckConfig) GetStartPeriodDuration() time.Duration {
	return time.Duration(h.StartPeriod) * time.Second
}

type ImpairmentData struct {
	Interface  string  `json:"interface"`
	Delay      string  `json:"delay"`
	Jitter     string  `json:"jitter"`
	PacketLoss float64 `json:"packet_loss"`
	Rate       int     `json:"rate"`
	Corruption float64 `json:"corruption"`
}

// MgmtDriver selects the management network implementation.
type MgmtDriver string

const (
	MgmtDriverBridge  MgmtDriver = "bridge"
	MgmtDriverMacvlan MgmtDriver = "macvlan"

	MacvlanModeBridge   = "bridge"
	MacvlanModePrivate  = "private"
	MacvlanModeVEPA     = "vepa"
	MacvlanModePassthru = "passthru"
)

// IsValid reports whether the driver is supported.
func (d MgmtDriver) IsValid() bool {
	return d == "" || d == MgmtDriverBridge || d == MgmtDriverMacvlan
}
