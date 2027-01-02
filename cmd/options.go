package cmd

import (
	"net"
	"os"
	"sync/atomic"
	"time"

	clabconstants "github.com/srl-labs/containerlab/constants"
	clabcore "github.com/srl-labs/containerlab/core"
	clabinternaltui "github.com/srl-labs/containerlab/internal/tui"
	clablabruntime "github.com/srl-labs/containerlab/labruntime"
	clabruntime "github.com/srl-labs/containerlab/runtime"
	clabruntimedocker "github.com/srl-labs/containerlab/runtime/docker"
)

const (
	multiToolImage             = "ghcr.io/srl-labs/network-multitool"
	defaultTimeout             = 120 * time.Second
	defaultLabRuntimeTimeout   = 10 * time.Minute
	defaultToolsServerPort     = 8080
	defaultToolsAPIServerPort  = 8090
	defaultToolsApiSSHBasePort = 2223
	defaultToolsApiSSHMaxPort  = 2322
	defaultToolsCertKeySize    = 2048
	defaultVxlanID             = 10
	defaultVxlanPort           = 14789
)

var optionsInstance *Options //nolint:gochecknoglobals

// GetOptions returns the global options instance if it exists
// or creates a new one with default values for all options.
func GetOptions() *Options {
	if optionsInstance == nil {
		optionsInstance = &Options{
			Global: &GlobalOptions{
				Timeout:  defaultTimeout,
				LogLevel: "info",
				Runtime:  clabruntimedocker.RuntimeName,
			},
			Filter:        &FilterOptions{},
			NodeLifecycle: &NodeLifecycleOptions{},
			Deploy: &DeployOptions{
				LabOwner: os.Getenv("CLAB_OWNER"),
			},
			Destroy: &DestroyOptions{},
			Save:    &SaveOptions{},
			Exec: &ExecOptions{
				Format: "plain",
			},
			TUI: &TUIOptions{Graphics: clabinternaltui.GraphicsAuto},
			Inspect: &InspectOptions{
				Format:           "table",
				InterfacesFormat: "table",
			},
			Logs: &LogsOptions{
				Tail: -1,
			},
			Capture: &CaptureOptions{
				Write:  "-",
				Format: "table",
			},
			Graph: &GraphOptions{
				Server:           "0.0.0.0:50080",
				MermaidDirection: "TD",
				DrawIOVersion:    "latest",
			},
			Events: &EventsOptions{
				Format:                "plain",
				IncludeInterfaceStats: false,
				StatsInterval:         time.Second,
			},
			ToolsAPI: &ToolsApiOptions{
				Image:          "ghcr.io/srl-labs/clab-api-server/clab-api-server:latest",
				Name:           "clab-api-server",
				Port:           defaultToolsAPIServerPort,
				Host:           "localhost",
				JWTExpiration:  "60m",
				UserGroup:      "clab_api",
				SuperUserGroup: "clab_admins",
				LogLevel:       "debug",
				GinMode:        "release",
				TLSEnable:      true,
				SSHBasePort:    defaultToolsApiSSHBasePort,
				SSHMaxPort:     defaultToolsApiSSHMaxPort,
				OutputFormat:   "table",
			},
			ToolsCert: &ToolsCertOptions{
				CommonName:       "containerlab.dev",
				Country:          "Internet",
				Locality:         "Server",
				Organization:     "Containerlab",
				OrganizationUnit: "Containerlab Tools",
				Expiry:           "87600h",
				KeySize:          defaultToolsCertKeySize,
				KeyAlgorithm:     "rsa",
				CANamePrefix:     "ca",
				CertNamePrefix:   "cert",
			},
			ToolsTxOffload: &ToolsDisableTxOffloadOptions{},
			ToolsGoTTY: &ToolsGoTTYOptions{
				Port:     defaultToolsServerPort,
				Username: "admin",
				Password: "admin",
				Shell:    "bash",
				Image:    multiToolImage,
				Format:   "table",
			},
			ToolsNetem: &ToolsNetemOptions{
				Format: "table",
			},
			ToolsSSHX: &ToolsSSHXOptions{
				Image:  multiToolImage,
				Format: "table",
			},
			ToolsVeth: &ToolsVethOptions{
				MTU: clabconstants.DefaultLinkMTU,
			},
			ToolsVxlan: &ToolsVxlanOptions{
				ID:             defaultVxlanID,
				DstPort:        defaultVxlanPort,
				SrcPort:        0,
				DeletionPrefix: "vx-",
			},
			ToolsSnapshot: &ToolsSnapshotOptions{
				OutputDir:     "./snapshots",
				Format:        "table",
				Timeout:       5 * time.Minute,
				MaxConcurrent: 0,
			},
			Version: &VersionOptions{
				Short: false,
				JSON:  false,
			},
		}
	}

	return optionsInstance
}

type Options struct {
	Global         *GlobalOptions
	Filter         *FilterOptions
	NodeLifecycle  *NodeLifecycleOptions
	Deploy         *DeployOptions
	Destroy        *DestroyOptions
	Save           *SaveOptions
	Exec           *ExecOptions
	TUI            *TUIOptions
	Inspect        *InspectOptions
	Graph          *GraphOptions
	Events         *EventsOptions
	Logs           *LogsOptions
	Capture        *CaptureOptions
	ToolsAPI       *ToolsApiOptions
	ToolsCert      *ToolsCertOptions
	ToolsTxOffload *ToolsDisableTxOffloadOptions
	ToolsGoTTY     *ToolsGoTTYOptions
	ToolsNetem     *ToolsNetemOptions
	ToolsSSHX      *ToolsSSHXOptions
	ToolsVeth      *ToolsVethOptions
	ToolsVxlan     *ToolsVxlanOptions
	ToolsSnapshot  *ToolsSnapshotOptions
	Version        *VersionOptions
}

func (o *Options) ToClabOptions() []clabcore.ClabOption {
	var clabOptions []clabcore.ClabOption

	clabOptions = append(
		clabOptions,
		o.Global.toClabOptions()...,
	)

	clabOptions = append(
		clabOptions,
		o.Filter.toClabOptions()...,
	)

	clabOptions = append(
		clabOptions,
		o.Deploy.toClabOptions()...,
	)

	clabOptions = append(
		clabOptions,
		o.Destroy.toClabOptions()...,
	)

	return clabOptions
}

func (o *Options) ToClabDestroyOptions() []clabcore.DestroyOption {
	destroyOptions := []clabcore.DestroyOption{
		clabcore.WithDestroyMaxWorkers(o.Deploy.MaxWorkers),
		clabcore.WithDestroyNodeFilter(o.Filter.NodeFilter),
	}

	if o.Destroy.KeepManagementNetwork {
		destroyOptions = append(
			destroyOptions,
			clabcore.WithDestroyKeepMgmtNet(),
		)
	}

	if o.Destroy.Cleanup {
		destroyOptions = append(
			destroyOptions,
			clabcore.WithDestroyCleanup(),
		)
	}

	if o.Global.GracefulShutdown {
		destroyOptions = append(
			destroyOptions,
			clabcore.WithDestroyGraceful(),
		)
	}

	if o.Destroy.All {
		destroyOptions = append(
			destroyOptions,
			clabcore.WithDestroyAll(),
		)

		if !o.Destroy.AutoApprove {
			destroyOptions = append(
				destroyOptions,
				clabcore.WithDestroyTerminalPrompt(),
			)
		}
	}

	if len(o.Global.VarsFiles) != 0 {
		destroyOptions = append(
			destroyOptions,
			clabcore.WithDestroyVarsFiles(o.Global.VarsFiles),
		)
	}

	return destroyOptions
}

func (o *Options) ToClabSaveOptions() []clabcore.SaveOption {
	if o.Save == nil || o.Save.Copy == "" {
		return nil
	}

	return []clabcore.SaveOption{
		clabcore.WithCopyOut(o.Save.Copy),
	}
}

type GlobalOptions struct {
	TopologyFile     string
	VarsFiles        []string
	TopologyName     string
	Namespace        string
	Timeout          time.Duration
	Runtime          string
	GracefulShutdown bool
	LogLevel         string
	DebugCount       int

	// special flag that should only be set by deploy, informs the context handler to destroy
	// (or not) when root context is canceled. The signal handler goroutine reads it while
	// deploy is running, so it is atomic.
	CleanOnCancel atomic.Bool

	// FinishOnCancel informs the context handler that the running command ends cleanly on its
	// own once the root context is canceled (capture finishes its output), so the handler
	// waits for it instead of exiting.
	FinishOnCancel atomic.Bool

	// special flag that is only set on deploy,
	// if true, the topology file backup is created at /tmp/.clab/bak
	BackupTopologyFile bool
}

func (o *GlobalOptions) toClabOptions() []clabcore.ClabOption {
	options := []clabcore.ClabOption{
		clabcore.WithTimeout(o.Timeout),
		clabcore.WithRuntime(
			o.Runtime,
			&clabruntime.RuntimeConfig{
				Debug:            o.DebugCount > 0,
				Timeout:          o.Timeout,
				GracefulShutdown: o.GracefulShutdown,
				LabNamespace:     o.Namespace,
			},
		),
		clabcore.WithDebug(o.DebugCount > 0),
	}

	if o.TopologyFile != "" {
		options = append(options, clabcore.WithTopoPath(o.TopologyFile, o.VarsFiles))
	} else if len(o.VarsFiles) != 0 {
		options = append(options, clabcore.WithTopologyVarsFiles(o.VarsFiles))
	}

	if o.TopologyName != "" {
		options = append(options, clabcore.WithTopologyName(o.TopologyName))
	}

	if o.TopologyFile == "" && o.TopologyName != "" &&
		!clablabruntime.IsLabRuntimeName(o.Runtime) {
		options = append(options, clabcore.WithTopologyFromLab(o.TopologyName, o.VarsFiles))
	}

	if o.BackupTopologyFile && o.TopologyFile != "" {
		options = append(options, clabcore.WithTopoBackup(o.TopologyFile))
	}

	return options
}

type FilterOptions struct {
	LabelFilter []string
	NodeFilter  []string
}

func (o *FilterOptions) toClabOptions() []clabcore.ClabOption {
	return []clabcore.ClabOption{
		clabcore.WithNodeFilter(o.NodeFilter),
	}
}

type NodeLifecycleOptions struct {
	Nodes []string
}

type DeployOptions struct {
	GenerateGraph            bool
	ManagementNetworkName    string
	ManagementIPv4Subnet     net.IPNet
	ManagementIPv6Subnet     net.IPNet
	Reconfigure              bool
	DryRun                   bool
	MaxWorkers               uint
	SkipPostDeploy           bool
	SkipLabDirectoryFileACLs bool
	ExportTemplate           string
	LabOwner                 string
	RestoreAll               string
	RestoreNodeSnapshots     []string
	ExportRenderedTopology   string
	NoTopologyCR             bool
	ImagePullSecret          string
	ExposeType               string
	NoPersistence            bool
	EmitCRs                  bool
}

func (o *DeployOptions) toClabOptions() []clabcore.ClabOption {
	options := []clabcore.ClabOption{
		clabcore.WithLabOwner(o.LabOwner),
	}

	if o.ManagementNetworkName != "" {
		options = append(options, clabcore.WithManagementNetworkName(o.ManagementNetworkName))
	}

	mgmtIPv4Subnet := o.ManagementIPv4Subnet.String()
	if mgmtIPv4Subnet != clabconstants.UnsetNetAddr {
		options = append(
			options,
			clabcore.WithManagementIpv4Subnet(mgmtIPv4Subnet),
		)
	}

	mgmtIPv6Subnet := o.ManagementIPv6Subnet.String()
	if mgmtIPv6Subnet != clabconstants.UnsetNetAddr {
		options = append(
			options,
			clabcore.WithManagementIpv6Subnet(mgmtIPv6Subnet),
		)
	}

	return options
}

type DestroyOptions struct {
	Cleanup               bool
	All                   bool
	KeepManagementNetwork bool
	AutoApprove           bool
}

func (o *DestroyOptions) toClabOptions() []clabcore.ClabOption {
	var options []clabcore.ClabOption

	if o.KeepManagementNetwork {
		options = append(options, clabcore.WithKeepMgmtNet())
	}

	return options
}

type SaveOptions struct {
	// Copy is the directory to copy the saved running configs to.
	Copy string
}

type ExecOptions struct {
	Format   string
	Commands []string
	Stdin    bool
	TTY      bool
}

type TUIOptions struct {
	Theme    string
	NoMouse  bool
	ReadOnly bool
	LabsDirs []string
	Demo     bool
	Graphics string
}

type LogsOptions struct {
	Node       string
	Tail       int64
	Follow     bool
	Timestamps bool
}

type InspectOptions struct {
	Format           string
	Details          bool
	Wide             bool
	Containers       bool
	InterfacesFormat string
	InterfacesNode   string
}

type GraphOptions struct {
	Server           string
	Template         string
	Offline          bool
	GenerateDotFile  bool
	GenerateMermaid  bool
	MermaidDirection string
	GenerateDrawIO   bool
	DrawIOVersion    string
	DrawIOArgs       []string
	StaticDirectory  string
}

type EventsOptions struct {
	Format                string
	IncludeInitialState   bool
	IncludeInterfaceStats bool
	StatsInterval         time.Duration
}

type ToolsApiOptions struct {
	Image          string
	Name           string
	Port           uint
	Host           string
	LabsDirectory  string
	JWTSecret      string
	JWTExpiration  string
	UserGroup      string
	SuperUserGroup string
	LogLevel       string
	GinMode        string
	TrustedProxies string
	TLSEnable      bool
	TLSCertFile    string
	TLSKeyFile     string
	SSHBasePort    uint
	SSHMaxPort     uint
	Owner          string
	OutputFormat   string
}

type ToolsCertOptions struct {
	CommonName       string
	Country          string
	Locality         string
	Organization     string
	OrganizationUnit string
	Expiry           string
	Path             string
	CANamePrefix     string
	CertNamePrefix   string
	CertHosts        []string
	CACertPath       string
	CAKeyPath        string
	KeySize          uint
	KeyAlgorithm     string
}

type ToolsDisableTxOffloadOptions struct {
	ContainerName string
}

type ToolsGoTTYOptions struct {
	ContainerName string
	Port          uint
	Username      string
	Password      string
	Shell         string
	Image         string
	Format        string
	Owner         string
}

type ToolsNetemOptions struct {
	ContainerName string
	Interface     string
	Delay         time.Duration
	Jitter        time.Duration
	Loss          float64
	Rate          uint64
	Corruption    float64
	Format        string
}

type ToolsSSHXOptions struct {
	ContainerName string
	EnableReaders bool
	Image         string
	Owner         string
	MountSSHDir   bool
	Format        string
}

type ToolsVethOptions struct {
	AEndpoint string
	BEndpoint string
	MTU       int
}

type ToolsVxlanOptions struct {
	Link           string
	ID             uint
	MTU            uint
	DstPort        uint
	SrcPort        uint
	Remote         string
	ParentDevice   string
	DeletionPrefix string
	DeletionName   string
}

type ToolsSnapshotOptions struct {
	OutputDir     string
	Format        string
	Timeout       time.Duration
	MaxConcurrent int
}

type VersionOptions struct {
	Short bool
	JSON  bool
}
