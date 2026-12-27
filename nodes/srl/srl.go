// Copyright 2020 Nokia
// Licensed under the BSD 3-Clause License.
// SPDX-License-Identifier: BSD-3-Clause

package srl

import (
	"bytes"
	"context"
	"embed"
	"errors"
	"fmt"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"text/template"
	"time"

	"github.com/charmbracelet/log"
	"golang.org/x/crypto/ssh"

	clabcert "github.com/srl-labs/containerlab/cert"
	clabconstants "github.com/srl-labs/containerlab/constants"
	clabexec "github.com/srl-labs/containerlab/exec"
	clabnodes "github.com/srl-labs/containerlab/nodes"
	clabnodesstate "github.com/srl-labs/containerlab/nodes/state"
	clabruntime "github.com/srl-labs/containerlab/runtime"
	clabtypes "github.com/srl-labs/containerlab/types"
	clabutils "github.com/srl-labs/containerlab/utils"
)

const (
	SRLinuxDefaultType = "ixr-d2l" // default srl node type

	readyTimeout = time.Minute * 5 // max wait time for node to boot

	generateable     = true
	generateIfFormat = "e1-%d"

	retryTimer = time.Second

	// defaultCfgPath is a path to a file with default config that clab adds on top of the factory
	// config. Default config is a config that adds some basic configuration to the node, such as
	// tls certs, gnmi/json-rpc, login-banner.
	defaultCfgPath = "/tmp/clab-default-config"
	// overlayCfgPath is a path to a file with additional config that clab adds on top of the
	// default config.
	// Partial config provided via startup-config parameter is an overlay config.
	overlayCfgPath = "/tmp/clab-overlay-config"

	srlShortPlatformName = "srl"
	srlLongPlatformName  = "nokia_srlinux"
	scrapliPlatformName  = srlLongPlatformName

	mgmt0InterfaceName = "mgmt0"
)

var (

	// additional config that clab adds on top of the factory config.
	//go:embed srl_default_config.go.tpl
	srlConfigCmdsTpl string

	kindNames = []string{srlShortPlatformName, srlLongPlatformName}
	srlSysctl = map[string]string{
		"net.ipv4.ip_forward":              "0",
		"net.ipv6.conf.all.disable_ipv6":   "0",
		"net.ipv6.conf.all.accept_dad":     "0",
		"net.ipv6.conf.default.accept_dad": "0",
		"net.ipv6.conf.all.autoconf":       "0",
		"net.ipv6.conf.default.autoconf":   "0",
	}
	defaultCredentials = clabnodes.NewCredentials("admin", "NokiaSrl1!")

	srlTypes = map[string]string{
		"ixsa1":      "7215IXSA1.yml",
		"ixs-a1":     "7215IXSA1.yml",
		"ixrd1":      "7220IXRD1.yml",
		"ixr-d1":     "7220IXRD1.yml",
		"ixrd2":      "7220IXRD2.yml",
		"ixr-d2":     "7220IXRD2.yml",
		"ixrd3":      "7220IXRD3.yml",
		"ixr-d3":     "7220IXRD3.yml",
		"ixrd2l":     "7220IXRD2L.yml",
		"ixr-d2l":    "7220IXRD2L.yml",
		"ixrd3l":     "7220IXRD3L.yml",
		"ixr-d3l":    "7220IXRD3L.yml",
		"ixrd4":      "7220IXRD4.yml",
		"ixr-d4":     "7220IXRD4.yml",
		"ixrd5":      "7220IXRD5.yml",
		"ixr-d5":     "7220IXRD5.yml",
		"ixrh2":      "7220IXRH2.yml",
		"ixr-h2":     "7220IXRH2.yml",
		"ixrh3":      "7220IXRH3.yml",
		"ixr-h3":     "7220IXRH3.yml",
		"ixrh4":      "7220IXRH4.yml",
		"ixr-h4":     "7220IXRH4.yml",
		"ixrh432d":   "7220IXRH4-32D.yml",
		"ixr-h4-32d": "7220IXRH4-32D.yml",
		"ixrh532d":   "7220IXRH5-32D.yml",
		"ixr-h5-32d": "7220IXRH5-32D.yml",
		"ixrh564d":   "7220IXRH5-64D.yml",
		"ixr-h5-64d": "7220IXRH5-64D.yml",
		"ixrh564o":   "7220IXRH5-64O.yml",
		"ixr-h5-64o": "7220IXRH5-64O.yml",
		"ixrh6":      "7220IXRH6.yml",
		"ixr-h6":     "7220IXRH6.yml",
		"ixr6":       "7250IXR6.yml",
		"ixr-6":      "7250IXR6.yml",
		"ixr6e":      "7250IXR6e-gen2cp-qsfpdd.yml",
		"ixr-6e":     "7250IXR6e-gen2cp-qsfpdd.yml",
		"ixr10":      "7250IXR10.yml",
		"ixr-10":     "7250IXR10.yml",
		"ixr10e":     "7250IXR10e-gen2cp-qsfpdd.yml",
		"ixr-10e":    "7250IXR10e-gen2cp-qsfpdd.yml",
		"ixr18e":     "7250IXR18e-qsfpdd.yml",
		"ixr-18e":    "7250IXR18e-qsfpdd.yml",

		"ixr-6e-gen2cp-qsfpdd":  "7250IXR6e-gen2cp-qsfpdd.yml",
		"ixr-6e-gen2cp-qsfp28":  "7250IXR6e-gen2cp-qsfp28.yml",
		"ixr-6e-gen2cp-sync":    "7250IXR6e-gen2cp-sync.yml",
		"ixr-6e-gen3-qsfpdd":    "7250IXR6e-gen3-qsfpdd.yml",
		"ixr-6e-gen3-osfp":      "7250IXR6e-gen3-osfp.yml",
		"ixr-10e-gen2cp-qsfpdd": "7250IXR10e-gen2cp-qsfpdd.yml",
		"ixr-10e-gen2cp-qsfp28": "7250IXR10e-gen2cp-qsfp28.yml",
		"ixr-10e-gen2cp-sync":   "7250IXR10e-gen2cp-sync.yml",
		"ixr-10e-gen3-qsfpdd":   "7250IXR10e-gen3-qsfpdd.yml",
		"ixr-10e-gen3-osfp":     "7250IXR10e-gen3-osfp.yml",
		"ixr-18e-qsfpdd":        "7250IXR18e-qsfpdd.yml",
		"ixr-18e-gen3-sync":     "7250IXR18e-gen3-sync.yml",
		"ixr-18e-gen3-osfp":     "7250IXR18e-gen3-osfp.yml",
		"sxr1x44s":              "7730SXR-1x-44s.yml",
		"sxr-1x-44s":            "7730SXR-1x-44s.yml",
		"sxr1d32d":              "7730SXR-1d-32d.yml",
		"sxr-1d-32d":            "7730SXR-1d-32d.yml",
		"sxr-1-32d":             "7730SXR-1-32d.yml",
		"ixrx1b":                "7250IXRX1b.yml",
		"ixr-x1b":               "7250IXRX1b.yml",
		"ixrx3b":                "7250IXRX3b.yml",
		"ixr-x3b":               "7250IXRX3b.yml",
		"ixr-x4":                "7250IXRX4-QSFP-DD.yml",
		"ixr-x4-d":              "7250IXRX4-QSFP-DD.yml",
	}

	srlEnv = map[string]string{"SRLINUX": "1"}

	//go:embed topology/*
	topologies embed.FS

	saveCmd          = `/opt/srlinux/bin/sr_cli -d "tools system configuration save"`
	mgmtServerRdyCmd = `/opt/srlinux/bin/sr_cli -d ` +
		`"info from state system app-management application mgmt_server state | grep running"`
	// readyForConfigCmd checks the output of a file on srlinux which will be populated once the
	// mgmt server is ready to accept config.
	readyForConfigCmd = "cat /etc/opt/srlinux/devices/app_ephemeral.mgmt_server.ready_for_config"

	srlCfgTpl, _ = template.New("clab-srl-default-config").Funcs(clabutils.CreateFuncs()).
			Parse(srlConfigCmdsTpl)

	requiredKernelVersion = &clabutils.KernelVersion{
		Major:    4,  //nolint:mnd
		Minor:    10, //nolint:mnd
		Revision: 0,
	}

	InterfaceRegexp = regexp.MustCompile(
		`ethernet-(?P<linecard>\d+)/(?P<port>\d+)(?:/(?P<channel>\d+))?`,
	)
	// normalizedInterfaceRegexp validates names after AddEndpoint maps interface aliases.
	normalizedInterfaceRegexp = regexp.MustCompile(
		`^(?:e[1-9]\d*-[1-9]\d*(?:-[1-9]\d*)?|` + mgmt0InterfaceName + `)$`,
	)
	InterfaceHelp = "ethernet-L/P, ethernet-L/P/C or eL-P, eL-P-C (where L, P, C >= 1)"
)

// Register registers the node in the NodeRegistry.
func Register(r *clabnodes.NodeRegistry) {
	generateNodeAttributes := clabnodes.NewGenerateNodeAttributes(generateable, generateIfFormat)
	platformOpts := &clabnodes.PlatformAttrs{
		ScrapliPlatformName: scrapliPlatformName,
	}

	nrea := clabnodes.NewNodeRegistryEntryAttributes(
		defaultCredentials,
		generateNodeAttributes,
		platformOpts,
	).WithKindSpecificConfig(kindSpecificConfig)

	r.Register(kindNames, func() clabnodes.Node {
		return new(srl)
	}, nrea)
}

// KindSpecificConfig is the nokia_srlinux kind-specific config, set as keys on the node definition.
type KindSpecificConfig struct {
	// Components are the line cards of a modular chassis.
	Components []*Component `json:"components,omitempty" yaml:"components,omitempty"`
	// CustomPrompt sets the containerlab CLI prompt. Defaults to true.
	CustomPrompt bool `json:"custom-prompt" yaml:"custom-prompt"`
	// EDADefaultGRPCServer adds the EDA TLS profile to the default mgmt gRPC server instead of
	// adding a dedicated eda-mgmt gRPC server.
	EDADefaultGRPCServer bool `json:"eda-default-grpc-server,omitempty" yaml:"eda-default-grpc-server,omitempty"` //nolint:lll
}

// SetDefaults implements clabnodes.KindSpecificConfigDefaulter.
func (c *KindSpecificConfig) SetDefaults() {
	c.CustomPrompt = true
}

// Component is an SR Linux line card.
type Component struct {
	Slot string `json:"slot,omitempty" yaml:"slot,omitempty"`
	Type string `json:"type,omitempty" yaml:"type,omitempty"`
}

var kindSpecificConfig clabnodes.KindSpecificConfigSpec[KindSpecificConfig]

type srl struct {
	clabnodes.DefaultNode
	// startup-config passed as a path to a file with CLI instructions will be read into this byte
	// slice
	startupCliCfg []byte

	// Params provided in Pre-Deploy, that srl uses in Post-Deploy phase
	// to generate certificates
	cert         *clabcert.Cert
	topologyName string
	// SSH public keys extracted from the clab host
	sshPubKeys []ssh.PublicKey
	// software version SR Linux node runs
	swVersion *SrlVersion
	// indicates if the node supports OpenConfig server
	supportsOpenconfig bool
	// holder of the node's network namespace
	netnsNode *clabnodes.NetnsHolder
}

func (*srl) LinkApplyMode(context.Context) clabnodes.LinkApplyMode {
	return clabnodes.LinkApplyModeLive
}

func (n *srl) kindSpecificCfg() *KindSpecificConfig { return kindSpecificConfig.Of(n.Cfg) }

func (n *srl) Init(cfg *clabtypes.NodeConfig, opts ...clabnodes.NodeOption) error {
	// Init DefaultNode
	n.DefaultNode = *clabnodes.NewDefaultNode(n)
	// set virtualization requirement
	n.HostRequirements.SSSE3 = true
	n.HostRequirements.MinVCPU = 2
	n.HostRequirements.MinVCPUFailAction = clabtypes.FailBehaviourError
	n.HostRequirements.MinAvailMemoryGb = 2
	n.HostRequirements.MinAvailMemoryGbFailAction = clabtypes.FailBehaviourLog

	n.Cfg = cfg

	// force cert creation for srlinux nodes as they by make use of tls certificate in the default
	// config
	n.Cfg.Certificate.Issue = new(true)

	for _, o := range opts {
		o(n)
	}

	if n.Cfg.NodeType != "" && !strings.Contains(n.Cfg.NodeType, "-") {
		log.Warn(
			"Deprecation notice",
			"notice",
			"You are using a deprecated SR Linux node type name. "+
				"Consider using a new format with dashes. Example: ixr-d2l, ixr-h5-64d, etc.\n"+
				"Deprecated type format will be removed after January 2026",
			"deprecated type",
			n.Cfg.NodeType,
		)
	}

	if n.Cfg.NodeType == "" {
		n.Cfg.NodeType = SRLinuxDefaultType
	}

	if _, found := srlTypes[n.Cfg.NodeType]; !found {
		keys := make([]string, 0, len(srlTypes))
		for key := range srlTypes {
			keys = append(keys, key)
		}

		return fmt.Errorf("wrong node type. '%s' doesn't exist. should be any of %s",
			n.Cfg.NodeType, strings.Join(keys, ", "))
	}

	// fail on an unusable components block here rather than midway through the deploy
	if _, err := resolveSRLTopology(n.Cfg); err != nil {
		return err
	}

	if len(n.kindSpecificCfg().Components) > 1 {
		log.Warn("Multiple line cards are rendered into the SR Linux topology file, but "+
			"deploying a node with more than one line card is not supported yet",
			"node", n.Cfg.ShortName, "line cards", len(n.kindSpecificCfg().Components))
	}

	if n.Cfg.Cmd == "" {
		// set default Cmd if it was not provided by a user
		// the additional touch is needed to support non docker runtimes
		n.Cfg.Cmd = "sudo -E bash -c 'touch /.dockerenv && /opt/srlinux/bin/sr_linux'"
	}

	n.Cfg.Env = clabutils.MergeStringMaps(srlEnv, n.Cfg.Env)

	// if user was not initialized to a value, use root
	if n.Cfg.User == "" {
		n.Cfg.User = "0:0"
	}

	// restart the node when it is rebooted from within.
	// unless-stopped is used, as some images exit with code 0 on reboot;
	// on-failure is enough once all supported images exit with a non-zero code.
	if n.Cfg.RestartPolicy == "" {
		n.Cfg.RestartPolicy = "unless-stopped"
	}

	maps.Copy(n.Cfg.Sysctls, srlSysctl)

	if n.Cfg.License != "" {
		// we mount a fixed path node.Labdir/license.key as the license referenced in topo file will
		// be copied to that path
		n.Cfg.Binds = append(n.Cfg.Binds, fmt.Sprint(
			filepath.Join(n.Cfg.LabDir, "license.key"), ":/opt/srlinux/etc/license.key:ro"))
	}

	// mount config directory
	cfgPath := filepath.Join(n.Cfg.LabDir, "config")
	n.Cfg.Binds = append(n.Cfg.Binds, fmt.Sprint(cfgPath, ":/etc/opt/srlinux/:rw"))

	// mount srlinux topology
	srcTopoPath := filepath.Join(n.Cfg.LabDir, "topology.yml")
	dstTopoPath := "/tmp/topology.yml"
	// if a user provided a topology file, it means that they want to use a custom srl topology file
	// in that case we do not need to mount the one for the provided type
	if !clabutils.DestinationBindMountExists(n.Cfg.Binds, dstTopoPath) {
		n.Cfg.Binds = append(n.Cfg.Binds, fmt.Sprint(srcTopoPath, ":", dstTopoPath, ":ro"))
	}

	// mounting /run/netnns as tmpfs ensures the network-instances
	// namespaces don't persist through stop/start/restarts.
	if n.Cfg.Tmpfs == nil {
		n.Cfg.Tmpfs = map[string]string{}
	}

	n.Cfg.Tmpfs["/run/netns"] = "rw,nosuid,nodev,noexec"

	n.InterfaceRegexp = InterfaceRegexp
	n.InterfaceHelp = InterfaceHelp

	return n.initNetnsNode()
}

func (n *srl) PreDeploy(ctx context.Context, params *clabnodes.PreDeployParams) error {
	clabutils.CreateDirectory(n.Cfg.LabDir, clabconstants.PermissionsOpen)

	// store provided pubkeys
	n.sshPubKeys = params.SSHPubKeys

	// store the certificate-related parameters
	// for cert generation to happen in Post-Deploy phase with mgmt IPs as SANs
	n.cert = params.Cert
	n.topologyName = params.TopologyName

	// platform specific pre-deploy actions
	// modular chassis boot in the mode required by the line card generation they are populated
	// with, unless the user pinned the mode explicitly.
	if n.Config().Env["SRL_CHASSIS_MODE"] == "" {
		topology, err := resolveSRLTopology(n.Cfg)
		if err != nil {
			return err
		}

		if topology.ChassisMode != "" {
			n.Config().Env["SRL_CHASSIS_MODE"] = topology.ChassisMode
		}
	}

	return n.createSRLFiles(ctx)
}

func (n *srl) Deploy(ctx context.Context, params *clabnodes.DeployParams) error {
	if n.netnsNode == nil {
		return n.DefaultNode.Deploy(ctx, params)
	}

	// network settings are finalized after Init, so the holder config is rebuilt here.
	*n.netnsNode.Config() = *n.newNetnsConfig()
	if err := n.netnsNode.Deploy(ctx, params); err != nil {
		return fmt.Errorf("deploy network namespace node %q: %w", n.netnsNode.GetShortName(), err)
	}

	n.Cfg.Env[clabconstants.ClabEnvIntfs] = strconv.Itoa(len(n.GetEndpoints()))

	cID, err := n.Runtime.CreateContainer(ctx, n.containerConfig())
	if err != nil {
		return err
	}

	if _, err := n.Runtime.StartContainer(ctx, cID, n); err != nil {
		return err
	}

	if err := n.linkNetns(ctx); err != nil {
		return err
	}

	n.SetState(clabnodesstate.Deployed)

	return nil
}

func (n *srl) Start(ctx context.Context) error {
	if n.netnsNode == nil || n.deployedWithoutNetnsNode(ctx) {
		return n.DefaultNode.Start(ctx)
	}

	if err := n.netnsNode.EnsureRunning(ctx, n.Cfg.ShortName); err != nil {
		return err
	}

	if err := n.DefaultNode.Start(ctx); err != nil {
		return err
	}

	return n.linkNetns(ctx)
}

// Stop also stops the holder, so that the next start gets a fresh network namespace without
// interfaces left behind by the stopped SR Linux container.
func (n *srl) Stop(ctx context.Context) error {
	if err := n.DefaultNode.Stop(ctx); err != nil || n.netnsNode == nil {
		return err
	}

	if n.netnsNode.GetContainerStatus(ctx) != clabruntime.Running {
		return nil
	}

	return n.Runtime.StopContainer(ctx, n.netnsNode.Config().LongName, n.netnsNode.StopSignal)
}

func (n *srl) Delete(ctx context.Context) error {
	if n.netnsNode == nil {
		return n.DefaultNode.Delete(ctx)
	}

	return errors.Join(n.DefaultNode.Delete(ctx), n.netnsNode.Delete(ctx))
}

// GetContainers returns the SR Linux container with the network settings of the holder.
// When only the holder exists, it is returned so that it is not orphaned on destroy.
func (n *srl) GetContainers(ctx context.Context) ([]clabruntime.GenericContainer, error) {
	cnts, err := n.DefaultNode.GetContainers(ctx)
	if n.netnsNode == nil {
		return cnts, err
	}

	if err != nil {
		if errors.Is(err, clabnodes.ErrContainersNotFound) {
			return n.netnsNode.GetContainers(ctx)
		}

		return nil, err
	}

	holder, err := n.netnsNode.GetContainers(ctx)
	if err != nil {
		if errors.Is(err, clabnodes.ErrContainersNotFound) {
			return cnts, nil
		}

		return nil, err
	}

	cnts[0].NetworkName = holder[0].NetworkName
	cnts[0].NetworkSettings = holder[0].NetworkSettings
	cnts[0].Ports = holder[0].Ports

	return cnts, nil
}

func (n *srl) PostDeploy(ctx context.Context, params *clabnodes.PostDeployParams) error {
	log.FromContext(ctx).Info("Running postdeploy actions",
		"kind", n.Cfg.Kind,
		"node", n.Cfg.ShortName)

	// generate the certificate
	certificate, err := n.LoadOrGenerateCertificate(ctx, n.cert, n.topologyName)
	if err != nil {
		return err
	}

	// set the certificate data
	n.Config().TLSCert = string(certificate.Cert)
	n.Config().TLSKey = string(certificate.Key)

	// Populate /etc/hosts for service discovery on mgmt interface
	if err := n.populateHosts(ctx, params.Nodes); err != nil {
		log.FromContext(ctx).Warnf("Unable to populate hosts for node %q: %v", n.Cfg.ShortName, err)
	}

	// start waiting for initial commit and mgmt server ready
	if err := n.Ready(ctx); err != nil {
		return err
	}

	n.swVersion, err = n.RunningVersion(ctx)
	if err != nil {
		return err
	}

	n.supportsOpenconfig, err = n.OpenConfigFeatureEnabled(ctx)
	if err != nil {
		return err
	}

	// return if config file is found in the lab directory.
	// This can be either if the startup-config has been mounted by that path
	// or the config has been previously generated and saved
	if clabutils.FileExists(filepath.Join(n.Cfg.LabDir, "config", "config.json")) {
		return nil
	}

	if err := n.addDefaultConfig(ctx); err != nil {
		return err
	}

	if err := n.addOverlayCLIConfig(ctx); err != nil {
		return err
	}

	// once default and overlay config is added, we can commit the config
	if err := n.commitConfig(ctx); err != nil {
		return err
	}

	return n.generateCheckpoint(ctx)
}

func (*srl) ExecInteractiveShell() []string { return []string{"/opt/srlinux/bin/sr_cli"} }

func (n *srl) SaveConfig(ctx context.Context) (*clabnodes.SaveConfigResult, error) {
	cmd, _ := clabexec.NewExecCmdFromString(saveCmd)

	execResult, err := n.RunExec(ctx, cmd)
	if err != nil {
		return nil, fmt.Errorf("%s: failed to execute cmd: %v", n.Cfg.ShortName, err)
	}

	if execResult.GetStdErrString() != "" {
		return nil, fmt.Errorf("%s errors: %s", n.Cfg.ShortName, execResult.GetStdErrString())
	}

	cfgPath := filepath.Join(n.Cfg.LabDir, "config", "config.json")

	log.FromContext(ctx).Infof(
		"saved SR Linux configuration from %s node. Output:\n%s",
		n.Cfg.ShortName,
		execResult.GetStdOutString(),
	)

	return &clabnodes.SaveConfigResult{
		ConfigPath: cfgPath,
	}, nil
}

// Ready returns when the node boot sequence reached the stage when it is ready to accept config
// commands
// returns an error if not ready by the expiry of the timer readyTimeout.
func (n *srl) Ready(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, readyTimeout)
	defer cancel()

	var err error

	log.FromContext(ctx).Debugf("Waiting for SR Linux node %q to boot...", n.Cfg.ShortName)

	for {
		select {
		case <-ctx.Done():
			return fmt.Errorf(
				"timed out waiting for SR Linux node %s to boot: %v",
				n.Cfg.ShortName,
				err,
			)
		default:
			// two commands are checked, first if the mgmt_server is running
			cmd, _ := clabexec.NewExecCmdFromString(mgmtServerRdyCmd)

			execResult, err := n.RunExec(ctx, cmd)
			if err != nil || (execResult != nil && execResult.GetReturnCode() != 0) {
				logMsg := "mgmt_server status check failed"

				if err != nil {
					logMsg += fmt.Sprintf(" error: %v", err)
				}

				if execResult != nil && execResult.GetReturnCode() != 0 {
					logMsg += fmt.Sprintf(", output: \n%s", execResult)
				}

				log.FromContext(ctx).Debug(logMsg)
				time.Sleep(retryTimer)

				continue
			}

			if execResult.GetStdErrString() != "" {
				log.FromContext(ctx).Debugf(
					"error during checking SR Linux boot status: %s",
					execResult.GetStdErrString(),
				)
				time.Sleep(retryTimer)

				continue
			}

			if !strings.Contains(execResult.GetStdOutString(), "running") {
				time.Sleep(retryTimer)

				continue
			}

			// once mgmt server is running, we need to check if it is ready to accept configuration
			// commands
			// this is done with checking readyForConfigCmd
			cmd, _ = clabexec.NewExecCmdFromString(readyForConfigCmd)

			execResult, err = n.RunExec(ctx, cmd)
			if err != nil {
				log.FromContext(ctx).Debugf("error during readyForConfigCmd execution: %s", err)
				time.Sleep(retryTimer)

				continue
			}

			if execResult.GetStdErrString() != "" {
				log.FromContext(ctx).Debugf(
					"readyForConfigCmd stderr: %s",
					execResult.GetStdErrString(),
				)
				time.Sleep(retryTimer)

				continue
			}

			if !strings.Contains(execResult.GetStdOutString(), "loaded initial configuration") {
				log.FromContext(ctx).Debugf(
					"Management server readiness files doesn't contain the marker string %s",
					execResult.GetStdOutString(),
				)
				time.Sleep(retryTimer)

				continue
			}

			log.FromContext(ctx).Debugf("Node %s is ready to accept configs", n.Cfg.ShortName)

			return nil
		}
	}
}

// checkKernelVersion emits a warning if the present kernel version is lower than the required one.
func (*srl) checkKernelVersion(ctx context.Context) error {
	// retrieve running kernel version
	kv, err := clabutils.GetKernelVersion(ctx)
	if err != nil {
		return err
	}

	// do the comparison
	if !kv.GreaterOrEqual(requiredKernelVersion) {
		log.FromContext(ctx).Infof(
			"Nokia SR Linux v23.3.1+ requires a kernel version greater than %s. Detected kernel version: %s",
			requiredKernelVersion,
			kv,
		)
	}

	return nil
}

func (n *srl) CheckDeploymentConditions(ctx context.Context) error {
	// perform the srl specific kernel version check
	err := n.checkKernelVersion(ctx)
	if err != nil {
		return err
	}

	return n.DefaultNode.CheckDeploymentConditions(ctx)
}

func (n *srl) createSRLFiles(ctx context.Context) error {
	log.FromContext(ctx).Debugf(
		"Creating directory structure for SRL container: %s",
		n.Cfg.ShortName,
	)

	var src string

	if n.Cfg.License != "" {
		// copy license file to node specific directory in lab
		src = n.Cfg.License

		licPath := filepath.Join(n.Cfg.LabDir, "license.key")
		if err := clabutils.CopyFile(context.Background(), src, licPath,
			clabconstants.PermissionsFileDefault); err != nil {
			return fmt.Errorf("CopyFile src %s -> dst %s failed %v", src, licPath, err)
		}

		log.FromContext(ctx).Debugf("CopyFile src %s -> dst %s succeeded", src, licPath)
	}

	// generate SRL topology file, including base MAC
	err := generateSRLTopologyFile(ctx, n.Cfg)
	if err != nil {
		return err
	}

	clabutils.CreateDirectory(path.Join(n.Cfg.LabDir, "config"),
		clabconstants.PermissionsOpen)

	// create repository files (for yum/apt) that
	// are mounted to srl container during the init phase
	err = n.createRepoFiles()
	if err != nil {
		return err
	}

	// generate a startup config file
	// if the node has a `startup-config:` statement, the file specified in that section
	// will be used as a template in GenerateConfig()
	var cfgTemplate string

	cfgPath := filepath.Join(n.Cfg.LabDir, "config", "config.json")
	if n.Cfg.StartupConfig != "" {
		log.FromContext(ctx).Debug("Reading startup-config", "file", n.Cfg.StartupConfig)

		c, err := os.ReadFile(n.Cfg.StartupConfig)
		if err != nil {
			return err
		}

		cBuf, err := clabutils.SubstituteEnvsAndTemplateWithEnv(
			bytes.NewReader(c),
			n.Cfg,
			n.Cfg.TopologyEnv,
		)
		if err != nil {
			return err
		}

		// Determine if startup-config is a JSON file
		// Get slice of data with optional leading whitespace removed.
		// See RFC 7159, Section 2 for the definition of JSON whitespace.
		x := bytes.TrimLeft(cBuf.Bytes(), " \t\r\n")

		isJSON := len(x) > 0 && x[0] == '{'
		if !isJSON {
			log.FromContext(ctx).Debugf(
				"startup-config passed to %s is in the CLI format. Will apply it in post-deploy stage",
				n.Cfg.ShortName,
			)

			n.startupCliCfg = cBuf.Bytes()

			// no need to generate and mount startup-config passed in a CLI format
			// as we will apply it over the top of a default config in the post deploy stage
			return nil
		}

		cfgTemplate = cBuf.String()
	}

	if cfgTemplate == "" {
		log.FromContext(ctx).Debugf(
			"configuration template for node %s is empty, skipping startup config file generation",
			n.Cfg.ShortName,
		)

		return nil
	}

	err = n.GenerateConfig(ctx, cfgPath, cfgTemplate)
	if err != nil {
		log.FromContext(ctx).Errorf("node=%s, failed to generate config: %v", n.Cfg.ShortName, err)
	}

	return err
}

// srlTemplateData top level data struct.
type srlTemplateData struct {
	TLSKey     string
	TLSCert    string
	TLSAnchor  string
	TLSConfig  string
	Banner     string
	IFaces     map[string]tplIFace
	SSHPubKeys string
	// AdminPassword is the CLI-quoted admin user password. Empty when the topology does not
	// override the kind default.
	AdminPassword string
	MgmtMTU       int
	MgmtIPMTU     int
	DNSServers    []string
	// EnableGNMIUnixSockServices enables GNMI unix socket services
	// for the node. This is needed for "23.10 <= ver < 24.3" versions
	EnableGNMIUnixSockServices bool
	// EnableCustomPrompt enables custom prompt with added newline
	// before the prompt.
	EnableCustomPrompt bool
	CustomPrompt       string
	// SNMPConfig is a string containing SNMP configuration
	SNMPConfig string
	// GRPCConfig is a string containing GRPC configuration
	GRPCConfig string
	// ACLConfig is a string containing ACL configuration
	ACLConfig string
	// NetconfConfig is a string containing Netconf server configuration
	NetconfConfig string
	// EDAConfig is a string containing EDA configuration
	EDAConfig string
	// OCServerConfig is a string containing OpenConfig server configuration
	OCServerConfig string
	// NDKServerConfig is a string containing NDK server configuration
	NDKServerConfig string
	// DNSServersConfig is a string containing DNS servers configuration
	DNSServersConfig string
}

// tplIFace template interface struct.
type tplIFace struct {
	BaseName    string // base interface excl. breakout
	FullName    string // full interface name incl. breakout
	HasBreakout bool
	Mtu         int
	IPv4        string
	IPv6        string
}

// adminPasswordOverride returns the CLI-quoted topology password for the admin user, or an empty
// string when the password is the kind default and nothing needs to be configured. SR Linux
// has a single built-in admin-user, so credentials with another username are not applied.
func (n *srl) adminPasswordOverride(ctx context.Context) string {
	creds := n.Cfg.Credentials
	if creds.Password == defaultCredentials.GetPassword() {
		return ""
	}

	if creds.Username != "admin" {
		log.FromContext(ctx).Warnf(
			"node %q: credentials username %q is not supported for SR Linux, "+
				"the password is only applied to the admin user",
			n.Cfg.ShortName, creds.Username)
	}

	return cliQuoted(creds.Password)
}

// cliQuoted returns s as a double-quoted CLI string.
func cliQuoted(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"`
}

// addDefaultConfig adds srl default configuration such as tls certs, gnmi/json-rpc, login-banner.
func (n *srl) addDefaultConfig(ctx context.Context) error {
	b, err := n.banner()
	if err != nil {
		return err
	}

	var dnsServers []string
	if n.Config().DNS != nil {
		dnsServers = n.Config().DNS.Servers
	}

	// tplData holds data used in templating of the default config snippet
	tplData := srlTemplateData{
		TLSKey:           n.Cfg.TLSKey,
		TLSCert:          n.Cfg.TLSCert,
		TLSAnchor:        n.Cfg.TLSAnchor,
		Banner:           b,
		IFaces:           map[string]tplIFace{},
		MgmtMTU:          0,
		MgmtIPMTU:        0,
		DNSServers:       dnsServers,
		SNMPConfig:       snmpv2Config,
		GRPCConfig:       grpcConfig,
		OCServerConfig:   "",
		NDKServerConfig:  "",
		DNSServersConfig: "",
		AdminPassword:    n.adminPasswordOverride(ctx),
	}

	if err := n.setVersionSpecificParams(ctx, &tplData); err != nil {
		return err
	}

	n.setCustomPrompt(ctx, &tplData)

	// set MgmtMTU to the MTU value of the runtime management network
	// so that the two MTUs match.
	tplData.MgmtIPMTU = n.Runtime.Mgmt().MTU

	if err := n.populateInterfaceConfig(&tplData); err != nil {
		return err
	}

	buf := new(bytes.Buffer)

	err = srlCfgTpl.Execute(buf, tplData)
	if err != nil {
		return err
	}

	log.FromContext(ctx).Debugf("Node %q additional config:\n%s", n.Cfg.ShortName, buf.String())

	// Copy overlay config to container
	tmpFilePath, err := clabutils.WriteToTempFile(buf.String())
	if err != nil {
		return err
	}
	defer os.Remove(tmpFilePath)

	err = n.Runtime.CopyToContainer(ctx, n.Cfg.LongName, defaultCfgPath, tmpFilePath)
	if err != nil {
		return fmt.Errorf("error copying configuration to container: %w", err)
	}

	// su to admin user to apply the default config
	// to make sure that the 'environment save' command will create
	// files with correct permissions
	cmd := clabexec.NewExecCmdFromSlice([]string{
		"bash", "-c",
		fmt.Sprintf("su -s /bin/bash admin -c '/opt/srlinux/bin/sr_cli -ed < %s'", defaultCfgPath),
	})

	execResult, err := n.RunExec(ctx, cmd)
	if err != nil {
		return err
	}

	log.FromContext(ctx).Debugf(
		"node %s. stdout: %s, stderr: %s",
		n.Cfg.ShortName,
		execResult.GetStdOutString(),
		execResult.GetStdErrString(),
	)

	return nil
}

// populateInterfaceConfig adds endpoint settings to the default configuration,
// returning an error for interface names that cannot be mapped to SR Linux interfaces.
func (n *srl) populateInterfaceConfig(tplData *srlTemplateData) error {
	const ethernetSplitParts = 3

	const ethernetMTUOverhead = 14

	for _, e := range n.Endpoints {
		ifName := e.GetIfaceName()

		// Runtime-discovered endpoints bypass topology interface-name validation.
		if !normalizedInterfaceRegexp.MatchString(ifName) {
			return fmt.Errorf(
				"invalid SR Linux interface %q: expected %s or %s",
				ifName, mgmt0InterfaceName, InterfaceHelp,
			)
		}

		// Restored runtime endpoints may have no topology link or configured MTU.
		mtu := clabconstants.DefaultLinkMTU
		if link := e.GetLink(); link != nil {
			mtu = link.GetMTU()
		}

		if ifName == mgmt0InterfaceName {
			if mtu != clabconstants.DefaultLinkMTU {
				tplData.MgmtMTU = mtu
				tplData.MgmtIPMTU = mtu - ethernetMTUOverhead
			}

			continue
		}

		ifNameParts := strings.SplitN(strings.TrimPrefix(ifName, "e"), "-", ethernetSplitParts)

		iface := tplIFace{}

		iface.BaseName = fmt.Sprintf("ethernet-%s/%s", ifNameParts[0], ifNameParts[1])
		if len(ifNameParts) == ethernetSplitParts {
			iface.FullName = fmt.Sprintf("%s/%s", iface.BaseName, ifNameParts[2])
			iface.HasBreakout = true
		} else {
			iface.FullName = iface.BaseName
		}

		if mtu != clabconstants.DefaultLinkMTU {
			iface.Mtu = mtu
		}

		if a := e.GetIPv4Addr(); a.IsValid() {
			iface.IPv4 = a.String()
		}

		if a := e.GetIPv6Addr(); a.IsValid() {
			iface.IPv6 = a.String()
		}

		tplData.IFaces[ifName] = iface
	}

	return nil
}

// addOverlayCLIConfig adds CLI formatted config that is read out of a file provided via
// startup-config directive.
func (n *srl) addOverlayCLIConfig(ctx context.Context) error {
	if len(n.startupCliCfg) == 0 {
		log.FromContext(ctx).Debugf(
			"node %q: startup-config empty, committing existing candidate",
			n.Config().ShortName,
		)

		return nil
	}

	cfgStr := string(n.startupCliCfg)

	log.FromContext(ctx).Debugf(
		"Node %q additional config from startup-config file %s:\n%s",
		n.Cfg.ShortName,
		n.Cfg.StartupConfig,
		cfgStr,
	)

	// Copy overlay config to container
	tmpFilePath, err := clabutils.WriteToTempFile(cfgStr)
	if err != nil {
		return err
	}
	defer os.Remove(tmpFilePath)

	err = n.Runtime.CopyToContainer(ctx, n.Cfg.LongName, overlayCfgPath, tmpFilePath)
	if err != nil {
		return fmt.Errorf("error copying configuration to container: %w", err)
	}

	// Load overlay config
	cmd := clabexec.NewExecCmdFromSlice([]string{
		"bash", "-c",
		fmt.Sprintf("su -s /bin/bash admin -c '/opt/srlinux/bin/sr_cli -ed < %s'", overlayCfgPath),
	})

	execResult, err := n.RunExec(ctx, cmd)
	if err != nil {
		return err
	}

	if execResult.GetStdErrString() != "" {
		return fmt.Errorf("%w:%s", clabnodes.ErrCommandExecError, execResult.GetStdErrString())
	}

	log.FromContext(ctx).Debugf(
		"node %s. stdout: %s, stderr: %s",
		n.Cfg.ShortName,
		execResult.GetStdOutString(),
		execResult.GetStdErrString(),
	)

	return nil
}

// commitConfig commits and saves default+overlay config to the startup-config file.
func (n *srl) commitConfig(ctx context.Context) error {
	log.FromContext(ctx).Debugf("Node %q: committing configuration", n.Cfg.ShortName)

	cmd, err := clabexec.NewExecCmdFromString(`bash -c "/opt/srlinux/bin/sr_cli -ed commit save"`)
	if err != nil {
		return err
	}

	execResult, err := n.RunExec(ctx, cmd)
	if err != nil {
		return err
	}

	if execResult.GetStdErrString() != "" {
		return fmt.Errorf("%w:%s", clabnodes.ErrCommandExecError, execResult.GetStdErrString())
	}

	log.FromContext(ctx).Debugf(
		"node %s. stdout: %s, stderr: %s",
		n.Cfg.ShortName,
		execResult.GetStdOutString(),
		execResult.GetStdErrString(),
	)

	return nil
}

func (n *srl) generateCheckpoint(ctx context.Context) error {
	cmd, err := clabexec.NewExecCmdFromString(
		`bash -c '/opt/srlinux/bin/sr_cli /tools system configuration generate-checkpoint ` +
			`name clab-initial comment \"set by containerlab\"'`,
	)
	if err != nil {
		return err
	}

	execResult, err := n.RunExec(ctx, cmd)
	if err != nil {
		return err
	}

	if execResult.GetStdErrString() != "" {
		return fmt.Errorf("%w:%s", clabnodes.ErrCommandExecError, execResult.GetStdErrString())
	}

	log.FromContext(ctx).Debugf(
		"node %s. stdout: %s, stderr: %s",
		n.Cfg.ShortName,
		execResult.GetStdOutString(),
		execResult.GetStdErrString(),
	)

	return nil
}

// populateHosts adds container hostnames for other nodes of a lab to SR Linux /etc/hosts file
// to mitigate the fact that srlinux uses non default netns for management and thus
// can't leverage docker DNS service.
func (n *srl) populateHosts(ctx context.Context, nodes map[string]clabnodes.Node) error {
	hosts, err := n.Runtime.GetHostsPath(ctx, n.Cfg.LongName)
	if err != nil {
		log.FromContext(ctx).Warnf(
			"Unable to locate /etc/hosts file for srl node %v: %v",
			n.Cfg.ShortName,
			err,
		)

		return err
	}

	var entriesv4, entriesv6 bytes.Buffer

	const (
		v4Prefix = "###### CLAB-v4-START ######"
		v4Suffix = "###### CLAB-v4-END ######"
		v6Prefix = "###### CLAB-v6-START ######"
		v6Suffix = "###### CLAB-v6-END ######"
	)
	fmt.Fprintf(&entriesv4, "\n%s\n", v4Prefix)
	fmt.Fprintf(&entriesv6, "\n%s\n", v6Prefix)

	for node, params := range nodes {
		if v4 := params.Config().MgmtIPv4Address; v4 != "" {
			fmt.Fprintf(&entriesv4, "%s\t%s\n", v4, node)
		}

		if v6 := params.Config().MgmtIPv6Address; v6 != "" {
			fmt.Fprintf(&entriesv6, "%s\t%s\n", v6, node)
		}
	}

	fmt.Fprintf(&entriesv4, "%s\n", v4Suffix)
	fmt.Fprintf(&entriesv6, "%s\n", v6Suffix)

	// world-writable for container /etc/hosts
	const hostsFilePerm = 0o666

	file, err := os.OpenFile(hosts, os.O_APPEND|os.O_WRONLY, hostsFilePerm) // skipcq: GSC-G302
	if err != nil {
		log.FromContext(ctx).Warnf(
			"Unable to open /etc/hosts file for srl node %v: %v",
			n.Cfg.ShortName,
			err,
		)

		return err
	}

	_, err = file.Write(entriesv4.Bytes())
	if err != nil {
		return err
	}

	_, err = file.Write(entriesv6.Bytes())
	if err != nil {
		return err
	}

	return file.Close()
}

func (n *srl) GetMappedInterfaceName(ifName string) (string, error) {
	captureGroups, err := clabutils.GetRegexpCaptureGroups(n.InterfaceRegexp, ifName)
	if err != nil {
		return "", err
	}

	indexGroups := []string{"linecard", "port", "channel"}
	parsedIndices := make(map[string]int)
	foundIndices := make(map[string]bool)

	for _, indexKey := range indexGroups {
		if index, found := captureGroups[indexKey]; found && index != "" {
			foundIndices[indexKey] = true

			parsedIndices[indexKey], err = strconv.Atoi(index)
			if err != nil {
				return "", fmt.Errorf(
					"%q parsed %s index %q could not be cast to an integer",
					ifName,
					indexKey,
					index,
				)
			}

			if parsedIndices[indexKey] < 1 {
				return "", fmt.Errorf(
					"%q parsed %q index %q does not match requirement >= 1",
					ifName,
					indexKey,
					index,
				)
			}
		} else {
			foundIndices[indexKey] = false
		}
	}

	if foundIndices["linecard"] && foundIndices["port"] {
		if foundIndices["channel"] {
			return fmt.Sprintf("e%d-%d-%d", parsedIndices["linecard"],
				parsedIndices["port"], parsedIndices["channel"]), nil
		} else {
			return fmt.Sprintf("e%d-%d", parsedIndices["linecard"], parsedIndices["port"]), nil
		}
	} else {
		return "", fmt.Errorf("%q missing linecard or port index", ifName)
	}
}

// CheckInterfaceName checks if a name of the interface referenced in the topology file correct.
func (n *srl) CheckInterfaceName() error {
	nm := strings.ToLower(n.Cfg.NetworkMode)

	err := n.CheckInterfaceOverlap()
	if err != nil {
		return err
	}

	for _, e := range n.Endpoints {
		if !normalizedInterfaceRegexp.MatchString(e.GetIfaceName()) {
			return fmt.Errorf(
				"nokia sr linux interface name %q doesn't match the required pattern: %s",
				e.GetIfaceName(),
				n.InterfaceHelp,
			)
		}

		if e.GetIfaceName() == mgmt0InterfaceName && nm != "none" {
			return fmt.Errorf(
				"mgmt0 interface name is not allowed for %s node when network mode is not set to none",
				n.Cfg.ShortName,
			)
		}
	}

	return nil
}

// createRepoFiles creates apt/ym repository files
// to enable srl nodes to install ndk apps.
func (n *srl) createRepoFiles() error {
	yumRepo := `[srlinux]
name=SR Linux NDK apps
baseurl=https://srlinux.fury.site/yum/
enabled=1
gpgcheck=0`

	aptRepo := `deb [trusted=yes] https://srlinux.fury.site/apt/ /`

	yumPath := n.Cfg.LabDir + "/yum.repo"

	err := clabutils.CreateFile(yumPath, yumRepo)
	if err != nil {
		return err
	}

	aptPath := n.Cfg.LabDir + "/apt.list"

	err = clabutils.CreateFile(aptPath, aptRepo)
	if err != nil {
		return err
	}

	// mount srlinux repository files
	n.Cfg.Binds = append(
		n.Cfg.Binds,
		yumPath+":/etc/yum.repos.d/srlinux.repo:ro",
		aptPath+":/etc/apt/sources.list.d/srlinux.list:ro")

	return nil
}
