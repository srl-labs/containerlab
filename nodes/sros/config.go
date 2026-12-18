package sros

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	clabutils "github.com/srl-labs/containerlab/utils"

	"github.com/beevik/etree"
	"github.com/charmbracelet/log"
	"golang.org/x/mod/semver"
)

// buildPKIImportXML builds the NETCONF action XML that imports a PEM file into the PKI store.
func buildPKIImportXML(inputURL, outputFile, importType string) string {
	action := etree.NewElement("action")
	action.CreateAttr("xmlns", "urn:ietf:params:xml:ns:yang:1")

	admin := action.CreateElement("admin")
	admin.CreateAttr("xmlns", "urn:nokia.com:sros:ns:yang:sr:oper-admin")

	importElem := admin.CreateElement("system").
		CreateElement("security").
		CreateElement("pki").
		CreateElement("import")

	// Add import parameters
	importElem.CreateElement("input-url").SetText(inputURL)
	importElem.CreateElement("output-file").SetText(outputFile)
	importElem.CreateElement("type").SetText(importType)
	importElem.CreateElement("format").SetText("pem")
	var buf bytes.Buffer
	action.WriteTo(&buf, &etree.WriteSettings{
		CanonicalText:    false,
		CanonicalAttrVal: false,
	})
	return buf.String()
}

// buildTLSProfileXML builds the TLS profile configuration XML.
func buildTLSProfileXML() string {
	config := etree.NewElement("config")
	configure := config.CreateElement("configure")
	configure.CreateAttr("xmlns", "urn:nokia.com:sros:ns:yang:sr:conf")
	configure.CreateAttr("xmlns:nc", "urn:ietf:params:xml:ns:netconf:base:1.0")

	certProfile := configure.CreateElement("system").
		CreateElement("security").
		CreateElement("tls").
		CreateElement("cert-profile")

	// Set operation attribute
	certProfile.CreateAttr("nc:operation", "merge")

	// Add profile configuration
	certProfile.CreateElement("cert-profile-name").SetText(tlsCertProfileName)
	certProfile.CreateElement("admin-state").SetText("enable")

	var buf bytes.Buffer
	config.WriteTo(&buf, &etree.WriteSettings{
		CanonicalText:    false,
		CanonicalAttrVal: false,
	})
	return buf.String()
}

// createSROSConfigFiles handles config generation for the SR-SIM kind.
// Flow: version detection → buildStartupConfig (default + partial) → GenerateConfig(dst, config).
func (n *sros) createSROSConfigFiles(ctx context.Context) error {
	// Get version from image before generating config
	if n.swVersion == nil {
		version, err := n.srosVersionFromImage(ctx)
		if err != nil {
			n.swVersion = n.parseVersionString(n.plat().fallbackVersion)
			log.FromContext(ctx).Warn("Failed to get SR OS version from image",
				"node", n.Cfg.ShortName, "version", n.swVersion, "error", err)
		} else {
			n.swVersion = version
			log.FromContext(ctx).Info("Retrieved SR OS version from image",
				"node", n.Cfg.ShortName,
				"version", fmt.Sprintf("%s.%s.%s", version.Major, version.Minor, version.Build))
		}
	}

	// Path pointing to the target config file under configCf3 dir
	cf3CfgFile := filepath.Join(
		n.Cfg.LabDir,
		n.Cfg.Env[envNokiaSrosSlot],
		configCf3,
		startupCfgName,
	)
	isPartial := clabutils.IsPartialConfigFile(n.Cfg.StartupConfig)

	// generate config and use that to boot node
	log.FromContext(ctx).Debug("Reading startup-config", "node", n.Cfg.ShortName, "startup-config",
		n.Cfg.StartupConfig, "isPartial", isPartial)

	startupConfig, err := n.buildStartupConfig(ctx, isPartial)
	if err != nil {
		return err
	}

	if startupConfig == "" {
		log.FromContext(ctx).Debug(
			"startup config is empty, skipping startup config file generation",
			"node",
			n.Cfg.ShortName,
		)
		return nil
	}

	return n.GenerateConfig(ctx, cf3CfgFile, startupConfig)
}

// buildStartupConfig returns the full startup config string: either from user file (full config)
// or from default + partial config generation. It does not return a template; the name is
// historical.
func (n *sros) buildStartupConfig(ctx context.Context, isPartial bool) (string, error) {
	// User provides full startup config
	if n.Cfg.StartupConfig != "" && !isPartial {
		c, err := os.ReadFile(n.Cfg.StartupConfig)
		if err != nil {
			return "", err
		}

		cBuf, err := clabutils.SubstituteEnvsAndTemplateWithEnv(
			bytes.NewReader(c),
			n.Cfg,
			n.Cfg.TopologyEnv,
		)
		if err != nil {
			return "", err
		}
		return cBuf.String(), nil
	}

	// Generate default config and optionally add partial config
	if err := n.addDefaultConfig(ctx); err != nil {
		return "", err
	}
	if err := n.addPartialConfig(ctx); err != nil {
		return "", err
	}

	return string(n.startupCliCfg), nil
}

// prepareConfigTemplateData prepares all data needed for template selection and execution.
// Service configs are filled from a single table-driven result: variant → getFullSnippetSet(v).
func (n *sros) prepareConfigTemplateData(ctx context.Context) (*srosTemplateData, error) {
	b, err := n.banner()
	if err != nil {
		return nil, err
	}

	componentConfig := ""
	if !isFullConfigFile(n.Cfg.StartupConfig) {
		componentConfig = n.generateComponentConfig(ctx)
	} else {
		log.FromContext(ctx).Debugf(
			"SR-SIM node %q has non-partial startup-config defined, skipping component config gen",
			n.Cfg.LongName,
		)
	}

	v := n.resolveConfigVariant()
	snippets := getFullSnippetSet(v)
	configMode := string(v.Mode)
	if v.ForceClassic {
		log.FromContext(ctx).Warn(
			"SAR-Hm nodes only support classic configuration mode. Overriding configuration mode to 'classic'",
			"node",
			n.Cfg.LongName,
			"node-type",
			strings.ToLower(n.Cfg.NodeType),
		)
		configMode = string(ConfigModeClassic)
		n.kindSpecificCfg().ConfigMode = ConfigModeClassic
	}

	tplData := &srosTemplateData{
		// Selection criteria
		NodeType:          strings.ToLower(n.Cfg.NodeType),
		ConfigurationMode: configMode,
		SwVersion:         n.swVersion,
		IsSecureGrpc:      *n.Cfg.Certificate.Issue,
		SrosLe25_10:       srosLe25_10(n.swVersion),

		// Node data
		Name:            n.Cfg.ShortName,
		TLSKey:          n.Cfg.TLSKey,
		TLSCert:         n.Cfg.TLSCert,
		TLSAnchor:       n.Cfg.TLSAnchor,
		Banner:          b,
		IFaces:          map[string]tplIFace{},
		MgmtMTU:         0,
		MgmtIPMTU:       n.Runtime.Mgmt().MTU,
		ComponentConfig: componentConfig,

		// Service configs from variant (single source of truth)
		SystemConfig:  snippets.SystemConfig,
		GRPCConfig:    snippets.GRPCConfig,
		SNMPConfig:    snippets.SNMPConfig,
		NetconfConfig: snippets.NetconfConfig,
		LoggingConfig: snippets.LoggingConfig,
		SSHConfig:     snippets.SSHConfig,
	}

	if n.Config().DNS != nil {
		tplData.DNSServers = append(tplData.DNSServers, n.Config().DNS.Servers...)
	}

	n.prepareSSHPubKeys(ctx, tplData)

	tplData.AdminUser = cliQuoted(n.Cfg.Credentials.Username)
	tplData.AdminPassword = cliQuoted(n.Cfg.Credentials.Password)

	return tplData, nil
}

// srosLe25_10 reports whether the image has a known SR OS release <= 25.10. Development
// versions reported as 0.0.0 are treated as the latest release.
func srosLe25_10(version *SrosVersion) bool {
	if version == nil || version.MajorMinorSemverString() == "v0.0" {
		return false
	}
	return semver.Compare(version.MajorMinorSemverString(), "v25.10") <= 0
}

// srosLe26_3 reports whether the image has a known SR OS release <= 26.3.
// Development versions reported as 0.0.0 are treated as the latest release.
func srosLe26_3(version *SrosVersion) bool {
	if version == nil || version.MajorMinorSemverString() == "v0.0" {
		return false
	}
	return semver.Compare(version.MajorMinorSemverString(), "v26.3") <= 0
}

// cliQuoted returns s as a double-quoted CLI string.
func cliQuoted(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"`
}

// addDefaultConfig adds sros default configuration such as tls certs, gnmi/json-rpc, login-banner,
// ssh keys.
func (n *sros) addDefaultConfig(ctx context.Context) error {
	// Prepare all template data
	tplData, err := n.prepareConfigTemplateData(ctx)
	if err != nil {
		return err
	}

	// Select appropriate template
	srosCfgTpl, err := n.selectConfigTemplate(tplData)
	if err != nil {
		return fmt.Errorf("failed to select config template: %w", err)
	}
	log.FromContext(ctx).Debug("Prepare SR OS config template", "template", srosCfgTpl.Name(),
		"node", n.Cfg.LongName,
		"configuration-mode", tplData.ConfigurationMode,
		"node-type", tplData.NodeType,
		"secure-grpc", tplData.IsSecureGrpc,
		"sw-version", tplData.SwVersion)

	// Execute template
	buf := new(bytes.Buffer)
	err = srosCfgTpl.Execute(buf, tplData)
	if err != nil {
		return err
	}

	if buf.Len() == 0 {
		log.FromContext(ctx).Warn(
			"Buffer empty, template parsing error",
			"node", n.Cfg.ShortName,
			"template", srosCfgTpl.Name(),
		)
	} else {
		log.FromContext(ctx).Debug("Additional default config parsed",
			"node", n.Cfg.ShortName,
			"template", srosCfgTpl.Name())
		n.startupCliCfg = append(n.startupCliCfg, buf.String()...)
	}

	return nil
}

// applyPartialConfig applies partial configuration to the SR OS.
func (n *sros) addPartialConfig(ctx context.Context) error {
	if n.Cfg.StartupConfig != "" {
		// b holds the configuration to be applied to the node
		b := &bytes.Buffer{}
		// apply partial configs if partial config is used
		if clabutils.IsPartialConfigFile(n.Cfg.StartupConfig) && n.isCPM("") {
			log.FromContext(ctx).Info("Adding configuration",
				"node", n.Cfg.LongName,
				"type", "partial",
				"source", n.Cfg.StartupConfig)

			r, err := os.Open(n.Cfg.StartupConfig)
			if err != nil {
				return err
			}

			defer r.Close() // skipcq: GO-S2307

			_, err = io.Copy(b, r)
			if err != nil {
				return err
			}

			configContent, err := clabutils.SubstituteEnvsAndTemplateWithEnv(
				b,
				n.Cfg,
				n.Cfg.TopologyEnv,
			)
			if err != nil {
				return err
			}
			if configContent.Len() == 0 {
				log.FromContext(ctx).Warn(
					"Buffer empty, PARTIAL config template parsing error",
					"node",
					n.Cfg.ShortName,
				)
			} else {
				log.FromContext(ctx).Debug("Additional PARTIAL config parsed", "node",
					n.Cfg.ShortName, "partial-config", configContent.String())
				n.startupCliCfg = append(n.startupCliCfg, configContent.String()...)
			}
		} else {
			log.FromContext(ctx).Warn(
				"Passed startup-config option, but it will not have any effect",
				"node",
				n.Cfg.ShortName,
			)
		}
	}
	return nil
}

// isConfigClassic reports whether the node is in classic or mixed configuration mode.
func (n *sros) isConfigClassic() bool {
	mode := n.kindSpecificCfg().ConfigMode
	return mode == ConfigModeClassic || mode == ConfigModeMixed
}

// isFullConfigFile returns true if the config file doesn't contain .partial substring
// and the config file is NOT nil (ie. startup config IS defined).
// it is intended that the 'c' arg is n.Cfg.StartupConfig.
func isFullConfigFile(c string) bool {
	return c != "" && !clabutils.IsPartialConfigFile(c)
}
