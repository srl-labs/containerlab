// Copyright 2026 Nokia
// Licensed under the BSD 3-Clause License.
// SPDX-License-Identifier: BSD-3-Clause

package sros

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	clablinks "github.com/srl-labs/containerlab/links"
	clabmocksmockruntime "github.com/srl-labs/containerlab/mocks/mockruntime"
	clabnodes "github.com/srl-labs/containerlab/nodes"
	clabruntime "github.com/srl-labs/containerlab/runtime"
	clabtypes "github.com/srl-labs/containerlab/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
)

func newCVSRTestConfig(name string) *clabtypes.NodeConfig {
	return &clabtypes.NodeConfig{
		Kind:            cvsrKindNames[0],
		ShortName:       name,
		LongName:        "clab-test-" + name,
		Fqdn:            name + ".test.io",
		MgmtIPv4Address: "172.20.20.10",
		CPUSet:          "2-3",
		Env:             map[string]string{},
		Sysctls:         map[string]string{},
		Certificate:     &clabtypes.CertificateConfig{},
	}
}

// newCVSRTestNode builds a nokia_cvsr node through the registry, like a lab does.
func newCVSRTestNode(t *testing.T, cfg *clabtypes.NodeConfig) (*sros, error) {
	t.Helper()

	r := clabnodes.NewNodeRegistry()
	Register(r)

	node, err := r.NewNodeOfKind(cvsrKindNames[0])
	require.NoError(t, err)

	n := node.(*sros)
	mgmt := &clabtypes.MgmtNet{
		IPv4Subnet: "172.20.20.0/24", IPv4Gw: "172.20.20.1",
		IPv6Subnet: "3fff:172:20:20::/64",
	}

	return n, n.Init(cfg, clabnodes.WithMgmtNet(mgmt))
}

func addTestEndpoints(t *testing.T, n *sros, names ...string) {
	t.Helper()

	for _, name := range names {
		require.NoError(t, n.AddEndpoint(
			clablinks.NewEndpointVeth(clablinks.NewEndpointGeneric(n, name, nil))))
	}
}

// addContiguousEndpoints links eth1..eth<count>, the ports of a node must be contiguous.
func addContiguousEndpoints(t *testing.T, n *sros, count int) {
	t.Helper()

	names := make([]string, 0, count)
	for i := 1; i <= count; i++ {
		names = append(names, fmt.Sprintf("eth%d", i))
	}

	addTestEndpoints(t, n, names...)
}

func TestCVSRInit(t *testing.T) {
	n, err := newCVSRTestNode(t, newCVSRTestConfig("v1"))
	require.NoError(t, err)

	assert.Same(t, cvsrPlatform, n.plat())
	assert.Equal(t, vsrNodeType, n.Cfg.NodeType)
	assert.Equal(t, cvsrMemoryDefault, n.Cfg.Memory)
	assert.Equal(t, "/bin/sh "+vsrInitScriptCtrPath, n.Cfg.Entrypoint)
	assert.Equal(t, vsrInterfaceHelp, n.InterfaceHelp)
	assert.Equal(t, clabnodes.LinkApplyModeRecreate, n.LinkApplyMode(context.Background()))
	assert.NotContains(t, n.Cfg.Env, "SRSIM")
	assert.NotContains(t, n.Cfg.Env, envNokiaSrosSlot)
	assert.True(t, n.isStandaloneNode())
}

func TestCVSRInitErrors(t *testing.T) {
	tests := map[string]struct {
		mutate func(cfg *clabtypes.NodeConfig)
		want   string
	}{
		"no mgmt-ipv4": {func(c *clabtypes.NodeConfig) { c.MgmtIPv4Address = "" }, "mgmt-ipv4"},
		"no cpu-set":   {func(c *clabtypes.NodeConfig) { c.CPUSet = "" }, "requires a cpu-set"},
		"one cpu":      {func(c *clabtypes.NodeConfig) { c.CPUSet = "4" }, "at least 2 CPUs"},
		"bad cpu-set":  {func(c *clabtypes.NodeConfig) { c.CPUSet = "4-x" }, "invalid cpu-set"},
		"type": {
			func(c *clabtypes.NodeConfig) { c.NodeType = "sr-1" },
			"does not take a type",
		},
		"classic": {func(c *clabtypes.NodeConfig) {
			kindSpecificConfig.Of(c).ConfigMode = ConfigModeClassic
		}, "config-mode"},
		"mixed": {func(c *clabtypes.NodeConfig) {
			kindSpecificConfig.Of(c).ConfigMode = ConfigModeMixed
		}, "config-mode"},
		"sfm": {func(c *clabtypes.NodeConfig) { kindSpecificConfig.Of(c).SFM = "sfm-s" }, "SFM"},
		"two components": {func(c *clabtypes.NodeConfig) {
			kindSpecificConfig.Of(c).Components = []*Component{{Slot: "A"}, {Slot: "B"}}
		}, "single component"},
		"component type": {func(c *clabtypes.NodeConfig) {
			kindSpecificConfig.Of(c).Components = []*Component{{Type: "cpm-v"}}
		}, "only the mda list"},
		"component slot": {func(c *clabtypes.NodeConfig) {
			kindSpecificConfig.Of(c).Components = []*Component{{Slot: "1"}}
		}, "only the mda list"},
		"srsim env": {func(c *clabtypes.NodeConfig) {
			c.Env[envNokiaSrosMDA+"_1"] = "m20-v"
		}, "NOKIA_SROS_MDA_1"},
		"bad mda": {func(c *clabtypes.NodeConfig) {
			kindSpecificConfig.Of(c).Components = []*Component{{MDA: MDAS{{Slot: 1, Type: "me6"}}}}
		}, "invalid MDA type"},
		"mda slot 5": {func(c *clabtypes.NodeConfig) {
			kindSpecificConfig.Of(c).Components = []*Component{
				{MDA: MDAS{{Slot: 5, Type: "m20-v"}}},
			}
		}, "MDA slot 5 is out of range"},
		"mda slot 0": {func(c *clabtypes.NodeConfig) {
			kindSpecificConfig.Of(c).Components = []*Component{
				{MDA: MDAS{{Slot: 0, Type: "m20-v"}}},
			}
		}, "MDA slot 0 is out of range"},
		"mda slot missing": {func(c *clabtypes.NodeConfig) {
			kindSpecificConfig.Of(c).Components = []*Component{
				{MDA: MDAS{{Type: "m20-v"}}},
			}
		}, "out of range"},
		"mda slot negative": {func(c *clabtypes.NodeConfig) {
			kindSpecificConfig.Of(c).Components = []*Component{
				{MDA: MDAS{{Slot: -1, Type: "m20-v"}}},
			}
		}, "out of range"},
		"mda slot twice": {func(c *clabtypes.NodeConfig) {
			kindSpecificConfig.Of(c).Components = []*Component{
				{MDA: MDAS{{Slot: 1, Type: "m20-v"}, {Slot: 1, Type: "isa-tunnel-v"}}},
			}
		}, "MDA slot 1 is defined twice"},
		"base mac": {func(c *clabtypes.NodeConfig) {
			c.Env[envVSRBaseMAC] = "fa:ac:ff"
		}, "6-byte MAC address"},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			cfg := newCVSRTestConfig("v1")
			tt.mutate(cfg)

			_, err := newCVSRTestNode(t, cfg)
			require.ErrorContains(t, err, tt.want)
		})
	}
}

func TestCVSRMDAs(t *testing.T) {
	tests := []struct {
		name string
		mdas MDAS
		want []string
	}{
		{name: "defaults", want: []string{"m20-v", "isa-tunnel-v"}},
		{
			name: "list replaces defaults",
			mdas: MDAS{{Slot: 1, Type: "m20-v"}},
			want: []string{"m20-v"},
		},
		{
			name: "gaps are none",
			mdas: MDAS{{Slot: 3, Type: "m20-v"}, {Slot: 1, Type: "m20-v"}},
			want: []string{"m20-v", "none", "m20-v"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := newCVSRTestConfig("v1")
			if tt.mdas != nil {
				kindSpecificConfig.Of(cfg).Components = []*Component{{MDA: tt.mdas}}
			}

			n, err := newCVSRTestNode(t, cfg)
			require.NoError(t, err)

			got, err := n.cvsrMDAs()
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestCVSRComponentConfig(t *testing.T) {
	n, err := newCVSRTestNode(t, newCVSRTestConfig("v1"))
	require.NoError(t, err)
	assert.Equal(t, "/configure card 1 card-type iom-v admin-state enable\n"+
		"/configure card 1 mda 1 mda-type m20-v admin-state enable\n"+
		"/configure card 1 mda 2 mda-type isa-tunnel-v admin-state enable\n",
		n.generateComponentConfig(context.Background()))

	cfg := newCVSRTestConfig("v2")
	kindSpecificConfig.Of(cfg).Components = []*Component{{MDA: MDAS{
		{Slot: 1, Type: "m20-v"}, {Slot: 3, Type: "isa-ms-v"},
	}}}
	n, err = newCVSRTestNode(t, cfg)
	require.NoError(t, err)
	assert.Equal(t, "/configure card 1 card-type iom-v admin-state enable\n"+
		"/configure card 1 mda 1 mda-type m20-v admin-state enable\n",
		n.generateComponentConfig(context.Background()))
}

func TestCVSRStartupConfig(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockRt := clabmocksmockruntime.NewMockContainerRuntime(ctrl)
	mockRt.EXPECT().Mgmt().Return(&clabtypes.MgmtNet{MTU: 1500}).AnyTimes()

	n, err := newCVSRTestNode(t, newCVSRTestConfig("v1"))
	require.NoError(t, err)
	n.Cfg.Credentials = clabtypes.NodeCredentials{Username: "admin", Password: "NokiaSros1!"}
	n.WithRuntime(mockRt)
	n.swVersion = n.parseVersionString("26.10.R1")

	cfg, err := n.buildStartupConfig(context.Background(), false)
	require.NoError(t, err)
	assert.Contains(t, cfg, "/configure system name v1\n")
	assert.Contains(t, cfg, "/configure card 1 card-type iom-v admin-state enable\n")
	assert.Contains(t, cfg, "netconf listen admin-state enable")
}

func TestCVSRInterfaces(t *testing.T) {
	cfg := newCVSRTestConfig("v1")
	kindSpecificConfig.Of(cfg).Components = []*Component{{MDA: MDAS{
		{Slot: 1, Type: "m20-v"}, {Slot: 2, Type: "m20-v"},
	}}}
	n, err := newCVSRTestNode(t, cfg)
	require.NoError(t, err)

	addTestEndpoints(t, n, "1/2/1")
	assert.Equal(t, []string{"eth21"}, n.endpointNames())
	assert.Equal(t, "1/2/1", n.Endpoints[0].GetIfaceAlias())
	assert.ErrorContains(t, n.CheckInterfaceName(), "eth1 is not linked")

	err = n.AddEndpoint(clablinks.NewEndpointVeth(clablinks.NewEndpointGeneric(n, "1/3/1", nil)))
	assert.ErrorContains(t, err, "MDA 3 is not configured")

	cfg = newCVSRTestConfig("v4")
	kindSpecificConfig.Of(cfg).Components = []*Component{{MDA: MDAS{
		{Slot: 1, Type: "m20-v"}, {Slot: 2, Type: "m20-v"},
	}}}
	n, err = newCVSRTestNode(t, cfg)
	require.NoError(t, err)
	addContiguousEndpoints(t, n, 20)
	addTestEndpoints(t, n, "1/2/1")
	assert.Equal(t, "eth21", n.endpointNames()[20])
	require.NoError(t, n.CheckInterfaceName())

	n, err = newCVSRTestNode(t, newCVSRTestConfig("v2"))
	require.NoError(t, err)
	addContiguousEndpoints(t, n, 21)
	assert.ErrorContains(t, n.CheckInterfaceName(), "beyond the 20 ports")

	n, err = newCVSRTestNode(t, newCVSRTestConfig("v3"))
	require.NoError(t, err)
	addTestEndpoints(t, n, "eth0")
	assert.ErrorContains(t, n.CheckInterfaceName(), "out of range")
}

func TestCVSRMgmtIPAddrPrefersIPv4(t *testing.T) {
	cfg := newCVSRTestConfig("v1")
	cfg.MgmtIPv6Address = "3fff:172:20:20::10"
	n, err := newCVSRTestNode(t, cfg)
	require.NoError(t, err)

	addr, err := n.MgmtIPAddr(context.Background())
	require.NoError(t, err)
	assert.Equal(t, "172.20.20.10", addr)
}

func TestCVSRWriteValues(t *testing.T) {
	license := filepath.Join(t.TempDir(), "license.txt")
	require.NoError(t, os.WriteFile(license, []byte("lic"), 0o644))

	cfg := newCVSRTestConfig("v1")
	cfg.LabDir = t.TempDir()
	cfg.License = license
	cfg.MgmtIPv6Address = "3fff:172:20:20::10"
	cfg.DNS = &clabtypes.DNSConfig{Servers: []string{"10.0.0.1", "10.0.0.2"}}
	n, err := newCVSRTestNode(t, cfg)
	require.NoError(t, err)
	addTestEndpoints(t, n, "1/1/1", "1/1/2")

	cf3 := filepath.Join(cfg.LabDir, configCf3)
	require.NoError(t, os.MkdirAll(cf3, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(cf3, vsrBofName), []byte("stale"), 0o644))

	require.NoError(t, n.writeVSRValues(context.Background()))

	assert.NoFileExists(t, filepath.Join(cf3, vsrBofName))
	assert.FileExists(t, filepath.Join(cfg.LabDir, vsrInitScriptName))
	lic, err := os.ReadFile(filepath.Join(cf3, vsrLicenseName))
	require.NoError(t, err)
	assert.Equal(t, "lic", string(lic))

	b, err := os.ReadFile(filepath.Join(cfg.LabDir, vsrValuesCfgName))
	require.NoError(t, err)

	var v vsrValuesCfg
	require.NoError(t, json.Unmarshal(b, &v))
	assert.Len(t, v.Network.Interfaces, 2)
	assert.Equal(t, "eth2", v.Network.Interfaces[1].Name)
	assert.Equal(t, "172.20.20.10/24", v.System.ManagementInterface.IPAddressV4)
	assert.Equal(t, "3fff:172:20:20::10/64", v.System.ManagementInterface.IPAddressV6)
	assert.Equal(t, "172.20.20.1", v.System.ManagementInterface.NextHop)
	assert.Equal(t, "10.0.0.2", v.System.DNS.Secondary)
	assert.Equal(t, "route-reflector", v.System.DeploymentModel)
	assert.NotEmpty(t, v.System.BaseMacAddress)
	assert.NotEmpty(t, v.System.EmulatedSystemSecret)

	assert.Equal(t, "eth1 eth2", n.Cfg.Env[envVSRLinkIntfs])
	assert.Contains(t, n.Cfg.Binds,
		filepath.Join(cfg.LabDir, vsrValuesCfgName)+":"+vsrValuesCfgCtrPath+":ro")
}

func TestParseCPUSet(t *testing.T) {
	got, err := parseCPUSet("0-2, 8,10-11")
	require.NoError(t, err)
	assert.Equal(t, map[int]struct{}{0: {}, 1: {}, 2: {}, 8: {}, 10: {}, 11: {}}, got)

	for _, bad := range []string{"", "a", "3-1", "1-", "1,,2", "0-2000000000", "8192"} {
		_, err := parseCPUSet(bad)
		assert.Error(t, err, bad)
	}
}

func TestCVSRCPUSetOverlap(t *testing.T) {
	a, err := newCVSRTestNode(t, newCVSRTestConfig("a"))
	require.NoError(t, err)

	bCfg := newCVSRTestConfig("b")
	bCfg.CPUSet = "4-5"
	b, err := newCVSRTestNode(t, bCfg)
	require.NoError(t, err)

	srsim := newSrosInitTestNode("sr-1", nil)
	srsim.Cfg.Kind = kindNames[0]
	srsim.Cfg.CPUSet = "2-3"
	require.NoError(t, srsim.Init(srsim.Cfg))

	nodes := map[string]clabnodes.Node{"a": a, "b": b, "n1": srsim}
	assert.NoError(t, a.checkCVSRCPUSetOverlap(nodes))

	b.Cfg.CPUSet = "3-4"
	assert.ErrorContains(t, a.checkCVSRCPUSetOverlap(nodes), `nodes "a" and "b" share CPU 3`)
}

func TestVerifyImageSiblingKind(t *testing.T) {
	tests := []struct {
		name  string
		cvsr  bool
		title string
		want  string
	}{
		{name: "cvsr image on cvsr", cvsr: true, title: vsrImageTitle},
		{
			name:  "srsim image on cvsr",
			cvsr:  true,
			title: srosImageTitle,
			want:  "use kind: nokia_srsim",
		},
		{name: "cvsr image on srsim", title: vsrImageTitle, want: "use kind: nokia_cvsr"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			mockRt := clabmocksmockruntime.NewMockContainerRuntime(ctrl)
			mockRt.EXPECT().InspectImage(gomock.Any(), "img").Return(&clabruntime.ImageInspect{
				Config: clabruntime.ImageConfig{
					Labels: map[string]string{srosImageTitleLabel: tt.title},
				},
			}, nil)

			n := &sros{}
			if tt.cvsr {
				n.platform = cvsrPlatform
			}
			n.DefaultNode = *clabnodes.NewDefaultNode(n)
			n.Cfg = &clabtypes.NodeConfig{ShortName: "n1", Image: "img"}
			n.WithRuntime(mockRt)

			err := n.verifyImage(context.Background())
			if tt.want == "" {
				assert.NoError(t, err)
				return
			}
			assert.ErrorContains(t, err, tt.want)
		})
	}
}
