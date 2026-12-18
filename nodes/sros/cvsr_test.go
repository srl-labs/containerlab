// Copyright 2026 Nokia
// Licensed under the BSD 3-Clause License.
// SPDX-License-Identifier: BSD-3-Clause

package sros

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/charmbracelet/log"
	clabconstants "github.com/srl-labs/containerlab/constants"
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

func TestCVSRPlatformJoinsSharedMethods(t *testing.T) {
	assert.False(t, cvsrPlatform.requireSlot)
	assert.False(t, cvsrPlatform.mountLicense)
	assert.False(t, cvsrPlatform.chassisInfo)
	assert.Equal(
		t,
		[]readyProbe{{cmd: readyCmdVSR, label: "STARTUP PROBE"}},
		cvsrPlatform.readyProbes,
	)
	assert.NotNil(t, cvsrPlatform.checkDeploy)
	assert.NotNil(t, cvsrPlatform.onEndpoints)
	assert.NotNil(t, cvsrPlatform.beforeStart)
}

func TestCVSRInit(t *testing.T) {
	n, err := newCVSRTestNode(t, newCVSRTestConfig("v1"))
	require.NoError(t, err)

	assert.Same(t, cvsrPlatform, n.plat())
	assert.Equal(t, vsrNodeType, n.Cfg.NodeType)
	assert.Equal(t, cvsrMemoryDefault, n.Cfg.Memory)
	assert.Empty(t, n.Cfg.Entrypoint)
	assert.Equal(t, []string{"CMD", livenessCmdVSR}, n.Cfg.Healthcheck.Test)
	assert.Equal(t, "26.10.R1", cvsrPlatform.fallbackVersion)
	assert.Equal(t, vsrInterfaceHelp, n.InterfaceHelp)
	assert.Equal(t, clabnodes.LinkApplyModeRecreate, n.LinkApplyMode(context.Background()))
	assert.NotContains(t, n.Cfg.Env, "SRSIM")
	assert.NotContains(t, n.Cfg.Env, envNokiaSrosSlot)
	assert.True(t, n.isStandaloneNode())
}

func TestCVSRNetnsConfig(t *testing.T) {
	cfg := newCVSRTestConfig("v1")
	cfg.Image = "cvsr-image"
	cfg.Sysctls["kernel.shmmax"] = "4096"
	n, err := newCVSRTestNode(t, cfg)
	require.NoError(t, err)

	holder := n.cvsrNetnsConfig()
	assert.Equal(t, "clab-test-v1-netns", holder.LongName)
	assert.Equal(t, "v1", holder.Labels[clabconstants.RootNodeName])
	assert.Equal(t, "true", holder.Labels[clabconstants.InternalNode])
	assert.Equal(t, "cvsr-image", holder.Image)
	assert.Equal(t, "/bin/sh", holder.Entrypoint)
	assert.Empty(t, holder.CPUSet)
	assert.Equal(t, cfg.MgmtIPv4Address, holder.MgmtIPv4Address)
	assert.Contains(t, holder.Sysctls, "net.ipv4.conf.all.rp_filter")
	assert.NotContains(t, holder.Sysctls, "kernel.shmmax")

	app := n.cvsrContainerConfig()
	assert.Equal(t, "container:v1-netns", app.NetworkMode)
	assert.Empty(t, cfg.NetworkMode)
	assert.Equal(t, "cvsr-image", app.Image)
	assert.Empty(t, app.Entrypoint)
	assert.Equal(t, cfg.CPUSet, app.CPUSet)
	assert.Equal(t, map[string]string{"kernel.shmmax": "4096"}, app.Sysctls)
	assert.Contains(t, cfg.Sysctls, "net.ipv4.conf.all.rp_filter")
}

func TestCVSRDeployStagesOnlyHolder(t *testing.T) {
	n, err := newCVSRTestNode(t, newCVSRTestConfig("v1"))
	require.NoError(t, err)

	rt := clabmocksmockruntime.NewMockContainerRuntime(gomock.NewController(t))
	n.WithRuntime(rt)
	n.netnsNode.WithRuntime(rt)
	n.Cfg.MgmtIPv4Address = "172.20.20.11"

	gomock.InOrder(
		rt.EXPECT().CreateContainer(gomock.Any(), gomock.Cond(func(cfg *clabtypes.NodeConfig) bool {
			return cfg.LongName == "clab-test-v1-netns" && cfg.Image == n.Cfg.Image &&
				cfg.MgmtIPv4Address == "172.20.20.11"
		})).Return("holder-id", nil),
		rt.EXPECT().StartContainer(gomock.Any(), "holder-id", gomock.Any()).Return(nil, nil),
	)

	require.NoError(t, n.Deploy(context.Background(), &clabnodes.DeployParams{}))
	assert.True(t, n.cvsrPendingStart)
}

func TestCVSRRecreateHolderWithoutWorkload(t *testing.T) {
	n, err := newCVSRTestNode(t, newCVSRTestConfig("v1"))
	require.NoError(t, err)

	rt := clabmocksmockruntime.NewMockContainerRuntime(gomock.NewController(t))
	n.WithRuntime(rt)
	n.netnsNode.WithRuntime(rt)
	rt.EXPECT().GetContainerStatus(gomock.Any(), n.Cfg.LongName).Return(clabruntime.NotFound)
	rt.EXPECT().GetContainerStatus(gomock.Any(), n.netnsNode.Config().LongName).
		Return(clabruntime.Running)

	plan, err := n.GetReconcilePlan(context.Background(), &clabtypes.TopologyDiff{})
	require.NoError(t, err)
	assert.Equal(t, clabtypes.TopologyDiffActionRecreate, plan.Action)
}

func TestCVSRInitErrors(t *testing.T) {
	tests := map[string]struct {
		mutate func(cfg *clabtypes.NodeConfig)
		want   string
	}{
		"entrypoint": {
			func(c *clabtypes.NodeConfig) { c.Entrypoint = "/bin/sh" },
			"must use its image entrypoint",
		},
		"shared network namespace": {
			func(c *clabtypes.NodeConfig) { c.NetworkMode = "container:other" },
			"needs its own management network namespace",
		},
		"no cpu-set":  {func(c *clabtypes.NodeConfig) { c.CPUSet = "" }, "requires a cpu-set"},
		"one cpu":     {func(c *clabtypes.NodeConfig) { c.CPUSet = "4" }, "at least 2 CPUs"},
		"bad cpu-set": {func(c *clabtypes.NodeConfig) { c.CPUSet = "4-x" }, "invalid cpu-set"},
		"63 cpus":     {func(c *clabtypes.NodeConfig) { c.CPUSet = "0-62" }, "at most 62 CPUs"},
		"control cores text": {func(c *clabtypes.NodeConfig) {
			c.Env[envVSRControlCores] = "x"
		}, "must be a positive integer"},
		"control cores zero": {func(c *clabtypes.NodeConfig) {
			c.Env[envVSRControlCores] = "0"
		}, "must be a positive integer"},
		"control cores all": {func(c *clabtypes.NodeConfig) {
			c.Env[envVSRControlCores] = "2"
		}, "must be less than the number of cores"},
		"dispatcher cores 2": {func(c *clabtypes.NodeConfig) {
			c.Env[envVSRDispatcherCores] = "2"
		}, "must be 0 or 1"},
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
		"deployment model": {func(c *clabtypes.NodeConfig) {
			c.Env[envVSRDeploymentModel] = "turbo"
		}, "invalid deployment model"},
		"secret too short": {func(c *clabtypes.NodeConfig) {
			c.Env[envVSRSecret] = "12345678"
		}, "invalid emulated system secret"},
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
	assert.NoFileExists(t, filepath.Join(cfg.LabDir, "cvsr-init.sh"))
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

	assert.Equal(t, []string{
		filepath.Join(cfg.LabDir, vsrValuesCfgName) + ":" + vsrValuesCfgCtrPath + ":ro",
	}, n.Cfg.Binds)
}

// Without mgmt-ipv4 the containerlab IPAM sets the address, prefix length and gateway of the node
// before PreDeploy; values.cfg takes them from the node.
func TestCVSRAllocatedMgmtAddress(t *testing.T) {
	cfg := newCVSRTestConfig("v1")
	cfg.LabDir = t.TempDir()
	cfg.MgmtIPv4Address = ""
	n, err := newCVSRTestNode(t, cfg)
	require.NoError(t, err)

	assert.ErrorContains(t, n.checkCVSRMgmtAddress(), "none was allocated")
	assert.ErrorContains(t, n.writeVSRValues(context.Background()), "none was allocated")

	n.Cfg.MgmtIPv4Address = "10.1.2.3"
	n.Cfg.MgmtIPv4PrefixLength = 28
	n.Cfg.MgmtIPv4Gateway = "10.1.2.14"
	require.NoError(t, n.checkCVSRMgmtAddress())
	require.NoError(t, n.writeVSRValues(context.Background()))

	b, err := os.ReadFile(filepath.Join(cfg.LabDir, vsrValuesCfgName))
	require.NoError(t, err)

	var v vsrValuesCfg
	require.NoError(t, json.Unmarshal(b, &v))
	assert.Equal(t, "10.1.2.3/28", v.System.ManagementInterface.IPAddressV4)
	assert.Equal(t, "10.1.2.14", v.System.ManagementInterface.NextHop)
}

func TestCVSRUserHealthcheck(t *testing.T) {
	cfg := newCVSRTestConfig("v1")
	hc := &clabtypes.HealthcheckConfig{Test: []string{"CMD", "true"}}
	cfg.Healthcheck = hc

	n, err := newCVSRTestNode(t, cfg)
	require.NoError(t, err)
	assert.Same(t, hc, n.Cfg.Healthcheck)
}

func TestCVSRWriteValuesCPUs(t *testing.T) {
	cfg := newCVSRTestConfig("v1")
	cfg.LabDir = t.TempDir()
	cfg.CPUSet = "2-9"
	cfg.Env[envVSRControlCores] = "3"
	cfg.Env[envVSRDispatcherCores] = "1"
	n, err := newCVSRTestNode(t, cfg)
	require.NoError(t, err)

	require.NoError(t, n.writeVSRValues(context.Background()))

	b, err := os.ReadFile(filepath.Join(cfg.LabDir, vsrValuesCfgName))
	require.NoError(t, err)

	var v vsrValuesCfg
	require.NoError(t, json.Unmarshal(b, &v))
	assert.Equal(t, 8, v.Worker.Resources.CPU)
	assert.Equal(t, &vsrCPUsCfg{ControlCores: 3, DispatcherCores: 1}, v.System.CPUs)
}

func TestCVSRWriteValuesWorkerCPUWithoutTuning(t *testing.T) {
	cfg := newCVSRTestConfig("v1")
	cfg.LabDir = t.TempDir()
	n, err := newCVSRTestNode(t, cfg)
	require.NoError(t, err)

	require.NoError(t, n.writeVSRValues(context.Background()))

	b, err := os.ReadFile(filepath.Join(cfg.LabDir, vsrValuesCfgName))
	require.NoError(t, err)

	var v vsrValuesCfg
	require.NoError(t, json.Unmarshal(b, &v))
	assert.Equal(t, 2, v.Worker.Resources.CPU)
	assert.Nil(t, v.System.CPUs)
}

// With hyper-threading the entrypoint counts half the CPUs of the cpu-set.
func TestCVSRCPUTuningHyperthreading(t *testing.T) {
	cfg := newCVSRTestConfig("v1")
	cfg.CPUSet = "2-5"
	cfg.Env[envVSRControlCores] = "2"
	n, err := newCVSRTestNode(t, cfg)
	require.NoError(t, err)

	control, _, err := n.cvsrCPUTuning(false)
	require.NoError(t, err)
	assert.Equal(t, 2, control)

	_, _, err = n.cvsrCPUTuning(true)
	assert.ErrorContains(t, err, "half the CPUs")
}

// writeSysfs creates a fake /sys/devices/system with the given files.
func writeSysfs(t *testing.T, files map[string]string) {
	t.Helper()

	root := t.TempDir()
	for name, content := range files {
		path := filepath.Join(root, name)
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		require.NoError(t, os.WriteFile(path, []byte(content+"\n"), 0o644))
	}

	old := cvsrSysDevices
	cvsrSysDevices = root
	t.Cleanup(func() { cvsrSysDevices = old })
}

func TestCVSRCPUSetWarnings(t *testing.T) {
	// two NUMA nodes, four cores with two threads: the siblings are cpu N and N+4
	files := map[string]string{
		"cpu/online":         "0-7",
		"node/node0/cpulist": "0-1,4-5",
		"node/node1/cpulist": "2-3,6-7",
	}
	for c := range 8 {
		files[fmt.Sprintf("cpu/cpu%d/topology/thread_siblings_list", c)] = fmt.Sprintf(
			"%d,%d",
			c%4,
			c%4+4,
		)
	}
	writeSysfs(t, files)

	assert.True(t, hostHyperthreading())

	set := func(s string) map[int]struct{} {
		cpus, err := parseCPUSet(s)
		require.NoError(t, err)
		return cpus
	}

	assert.Empty(t, cvsrCPUSetWarnings(set("0-1,4-5")))

	w := cvsrCPUSetWarnings(set("0-3"))
	require.Len(t, w, 2)
	assert.Contains(t, w[0], "NUMA nodes [node0 node1]")
	assert.Contains(t, w[1], "splits hyper-thread siblings, CPUs [0 1 2 3]")

	w = cvsrCPUSetWarnings(set("0-1,4-5,8"))
	require.Len(t, w, 1)
	assert.Contains(t, w[0], "not online on the host: [8]")
}

func TestCVSRCPUSetWarningsNoSysfs(t *testing.T) {
	writeSysfs(t, nil)

	assert.False(t, hostHyperthreading())
	assert.Empty(t, cvsrCPUSetWarnings(map[int]struct{}{0: {}, 1: {}}))
}

func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()

	var buf bytes.Buffer
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })

	return &buf
}

func TestCVSRHostWarnings(t *testing.T) {
	writeSysfs(t, nil)
	buf := captureLog(t)

	cfg := newCVSRTestConfig("v1")
	cfg.Env[envVSRDeploymentModel] = "queue-scale"
	n, err := newCVSRTestNode(t, cfg)
	require.NoError(t, err)

	ep := clablinks.NewEndpointMacVlan(clablinks.NewEndpointGeneric(n, "eth1", nil))
	ep.Link = &clablinks.LinkMacVlan{
		LinkCommonParams: clablinks.LinkCommonParams{MTU: 1500},
	}
	require.NoError(t, n.AddEndpoint(ep))

	require.NoError(t, n.checkCVSRHost(context.Background()))
	assert.Contains(t, buf.String(), "supports only the route-reflector deployment model")
	assert.Contains(t, buf.String(), "MTU of at least 9000")
}

func TestCVSRLabKernelModuleWarning(t *testing.T) {
	cvsrKernelModules = []string{"clab-missing-module"}
	t.Cleanup(func() { cvsrKernelModules = []string{"vrf", "cpuid"} })

	mk := func(name, cpus string) *sros {
		cfg := newCVSRTestConfig(name)
		cfg.CPUSet = cpus
		n, err := newCVSRTestNode(t, cfg)
		require.NoError(t, err)
		return n
	}

	a, b, c := mk("a", "2-3"), mk("b", "4-5"), mk("c", "6-7")
	nodes := map[string]clabnodes.Node{"a": a, "b": b, "c": c}

	buf := captureLog(t)
	require.NoError(t, b.CheckLabConditions(nodes))
	require.NoError(t, c.CheckLabConditions(nodes))
	assert.Empty(t, buf.String(), "only the first node of the lab warns")

	require.NoError(t, a.CheckLabConditions(nodes))
	assert.Equal(t, 1, strings.Count(buf.String(), "kernel module that is not loaded"))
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
