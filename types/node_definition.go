package types

import (
	"fmt"
	"os"
	"strings"

	"gopkg.in/yaml.v2"
)

const (
	importEnvsKey = "__IMPORT_ENVS"
)

// LinkApplyMode describes how apply should handle dataplane link changes for a
// node that already exists in the running lab.
type LinkApplyMode string

const (
	// LinkApplyModeRecreate deletes and creates the node so generated runtime
	// metadata, container env, binds, and startup files are rebuilt.
	LinkApplyModeRecreate LinkApplyMode = "recreate"
	// LinkApplyModeRestart adds/removes links first and then restarts the same
	// container object.
	LinkApplyModeRestart LinkApplyMode = "restart"
	// LinkApplyModeLive applies link changes directly without node lifecycle
	// actions.
	LinkApplyModeLive LinkApplyMode = "live"
)

// IsValid reports whether m is a supported explicit link apply mode. Empty is
// not a valid explicit mode; it means no override was configured.
func (m LinkApplyMode) IsValid() bool {
	switch m {
	case LinkApplyModeLive, LinkApplyModeRestart, LinkApplyModeRecreate:
		return true
	default:
		return false
	}
}

// NodeCredentials holds login material for SSH/NETCONF/GNMI/etc. (topology
// defaults/kinds/groups/nodes).
type NodeCredentials struct {
	Username string `json:"username,omitempty" yaml:"username,omitempty"`
	Password string `json:"-" yaml:"password,omitempty"`
	// IdentityFile is the path to the SSH private key used to authenticate against the node.
	// When set it is rendered as an IdentityFile directive in the generated ssh_config. Relative
	// paths are resolved against the topology directory and a leading ~ is expanded; the value is
	// double-quoted on render so spaces are handled.
	IdentityFile string `json:"identity-file,omitempty" yaml:"identity-file,omitempty"`
}

// NodeDefinition represents a configuration a given node can have in the lab definition file.
type NodeDefinition struct {
	Kind          string `yaml:"kind,omitempty"`
	Group         string `yaml:"group,omitempty"`
	Type          string `yaml:"type,omitempty"`
	StartupConfig string `yaml:"startup-config,omitempty"`
	// StartupConfigPath is where the linux kind bind-mounts the rendered
	// startup-config. Other kinds ignore it.
	StartupConfigPath     string            `yaml:"startup-config-path,omitempty"`
	StartupDelay          uint              `yaml:"startup-delay,omitempty"`
	EnforceStartupConfig  *bool             `yaml:"enforce-startup-config,omitempty"`
	SuppressStartupConfig *bool             `yaml:"suppress-startup-config,omitempty"`
	AutoRemove            *bool             `yaml:"auto-remove,omitempty"`
	RestartPolicy         string            `yaml:"restart-policy,omitempty"`
	Config                *ConfigDispatcher `yaml:"config,omitempty"`
	Image                 string            `yaml:"image,omitempty"`
	ImagePullPolicy       string            `yaml:"image-pull-policy,omitempty"`
	License               string            `yaml:"license,omitempty"`
	Position              string            `yaml:"position,omitempty"`
	// Hostname overrides the container hostname. When unset, the topology node name is used.
	Hostname   string `yaml:"hostname,omitempty"`
	Entrypoint string `yaml:"entrypoint,omitempty"`
	Cmd        string `yaml:"cmd,omitempty"`
	// list of commands to run in container
	Exec []string `yaml:"exec,omitempty"`
	// list of bind mount compatible strings
	Binds []string `yaml:"binds,omitempty"`
	// list of volume mount compatible strings
	Volumes []string `yaml:"volumes,omitempty"`
	// list of devices to map in the container
	Devices []string `yaml:"devices,omitempty"`
	// List of capabilities to add for the container
	CapAdd []string `yaml:"cap-add,omitempty"`
	// Run the container in privileged mode.
	Privileged *bool `yaml:"privileged,omitempty"`
	// Cgroup namespace mode for the container.
	CgroupnsMode string `yaml:"cgroupns-mode,omitempty"`
	// Parent cgroup for the container.
	CgroupParent string `yaml:"cgroup-parent,omitempty"`
	// PID namespace mode for the container.
	PidMode string `yaml:"pid-mode,omitempty"`
	// Tmpfs mounts to add to the container, keyed by destination path.
	Tmpfs map[string]string `yaml:"tmpfs,omitempty"`
	// Security options to apply to the container runtime.
	SecurityOpts []string `yaml:"security-opts,omitempty"`
	// Set the shared memory size allocated to the container
	ShmSize string `yaml:"shm-size,omitempty"`
	// list of port bindings
	Ports []string `yaml:"ports,omitempty"`
	// user-defined IPv4 address in the management network
	MgmtIPv4 string `yaml:"mgmt-ipv4,omitempty"`
	// user-defined IPv6 address in the management network
	MgmtIPv6 string `yaml:"mgmt-ipv6,omitempty"`
	// environment variables
	Env map[string]string `yaml:"env,omitempty"`
	// external file containing environment variables
	EnvFiles []string `yaml:"env-files,omitempty"`
	// linux user used in a container
	User string `yaml:"user,omitempty"`
	// container labels
	Labels map[string]string `yaml:"labels,omitempty"`
	// container networking mode. if set to `host` the host networking will be used for this node,
	//  else bridged network
	NetworkMode string `yaml:"network-mode,omitempty"`
	// network name of the `mgmt` list entry the node attaches to
	MgmtNet string `yaml:"mgmt-net,omitempty"`
	// Override container runtime
	Runtime string `yaml:"runtime,omitempty"`
	// Set node CPU (cgroup or hypervisor)
	CPU float64 `yaml:"cpu,omitempty"`
	// Set node CPUs to use
	CPUSet string `yaml:"cpu-set,omitempty"`
	// Set node Memory (cgroup or hypervisor)
	Memory string `yaml:"memory,omitempty"`
	// Set the nodes Sysctl
	Sysctls map[string]string `yaml:"sysctls,omitempty"`
	// Credentials for SSH/NETCONF/GNMI/etc. (overrides kind default when set).
	Credentials NodeCredentials `yaml:"credentials,omitempty"`
	// Deployment stages
	Stages *Stages `yaml:"stages,omitempty"`
	// DNS configuration
	DNS *DNSConfig `yaml:"dns,omitempty"`
	// Certificate configuration
	Certificate *CertificateConfig `yaml:"certificate,omitempty"`
	// Healthcheck configuration
	HealthCheck *HealthcheckConfig `yaml:"healthcheck,omitempty"`
	// Network aliases
	Aliases []string `yaml:"aliases,omitempty"`
	// LinkApplyMode is how `containerlab apply` handles dataplane link changes for this node:
	// live, restart or recreate. Overrides the kind's own declaration.
	LinkApplyMode LinkApplyMode `yaml:"link-apply-mode,omitempty"`
	// KindSpecificConfig holds the keys not known to the generic node definition. They are the
	// kind-specific config, decoded strictly into the kind's config type at node creation.
	KindSpecificConfig map[string]any `yaml:"-"`
}

// Interface compliance.
var (
	_ yaml.Unmarshaler = &NodeDefinition{}
	_ yaml.Marshaler   = NodeDefinition{}
)

// UnmarshalYAML is a custom unmarshaler for NodeDefinition type that allows to map old attributes
// to new ones.
func (n *NodeDefinition) UnmarshalYAML(unmarshal func(any) error) error {
	// define an alias type to avoid recursion during unmarshaling
	type NodeDefinitionAlias NodeDefinition

	// NodeDefinitionWithDeprecatedFields can contain fields that are deprecated
	// but still supported for backward compatibility.
	type NodeDefinitionWithDeprecatedFields struct {
		NodeDefinitionAlias `yaml:",inline"`
		LegacyUsername      string `yaml:"username,omitempty"`
		LegacyPassword      string `yaml:"password,omitempty"`
		// the inline map must sit on this wrapper; yaml.v2 ignores it inside the inlined alias.
		KindSpecificConfig map[string]any `yaml:",inline"`
	}

	nd := &NodeDefinitionWithDeprecatedFields{}

	nd.NodeDefinitionAlias = NodeDefinitionAlias(*n)
	if err := unmarshal(nd); err != nil {
		return err
	}

	*n = NodeDefinition(nd.NodeDefinitionAlias)
	n.KindSpecificConfig = nd.KindSpecificConfig

	if _, ok := n.KindSpecificConfig["extras"]; ok {
		return fmt.Errorf(
			`the "extras" node field is removed; ` +
				"set its kind-specific config keys directly on the node definition instead - " +
				"see https://containerlab.dev/manual/nodes/#kind-specific-config",
		)
	}

	if nd.LegacyUsername != "" && n.Credentials.Username == "" {
		n.Credentials.Username = nd.LegacyUsername
	}
	if nd.LegacyPassword != "" && n.Credentials.Password == "" {
		n.Credentials.Password = nd.LegacyPassword
	}

	return nil
}

// MarshalYAML renders KindSpecificConfig inline next to the generic fields, mirroring
// UnmarshalYAML.
func (n NodeDefinition) MarshalYAML() (any, error) {
	type NodeDefinitionAlias NodeDefinition

	return struct {
		NodeDefinitionAlias `yaml:",inline"`
		KindSpecificConfig  map[string]any `yaml:",inline"`
	}{NodeDefinitionAlias(n), n.KindSpecificConfig}, nil
}

// ImportEnvs imports all environment variables defined in the shell
// if __IMPORT_ENVS is set to true.
func (n *NodeDefinition) ImportEnvs() {
	n.ImportEnvsFrom(nil)
}

// ImportEnvsFrom imports the env vars of env (key=value entries)
// if __IMPORT_ENVS is set to true. A nil env imports the process environment.
func (n *NodeDefinition) ImportEnvsFrom(env []string) {
	if n == nil || n.Env == nil {
		return
	}

	var importEnvs bool

	for k, v := range n.Env {
		if k == importEnvsKey && v == "true" {
			importEnvs = true
			break
		}
	}

	if !importEnvs {
		return
	}

	if env == nil {
		env = os.Environ()
	}

	for _, e := range env {
		kv := strings.SplitN(e, "=", 2)
		if len(kv) < 2 {
			continue
		}
		if _, exists := n.Env[kv[0]]; exists {
			continue
		}

		n.Env[kv[0]] = kv[1]
	}
}
