// Copyright 2026 NetPilot Labs
// Licensed under the BSD 3-Clause License.
// SPDX-License-Identifier: BSD-3-Clause

package mikrotik_chr

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	clablinks "github.com/srl-labs/containerlab/links"
	clabnodes "github.com/srl-labs/containerlab/nodes"
	clabtypes "github.com/srl-labs/containerlab/types"
)

func newInitialized(t *testing.T, cfg *clabtypes.NodeConfig) *mikrotikCHR {
	t.Helper()

	if cfg.Credentials.Username == "" {
		cfg.Credentials = clabtypes.NodeCredentials{Username: "admin", Password: "admin"}
	}

	n := new(mikrotikCHR)
	if err := n.Init(cfg); err != nil {
		t.Fatalf("Init failed: %v", err)
	}

	return n
}

func TestRegisteredKind(t *testing.T) {
	registry := clabnodes.NewNodeRegistry()
	Register(registry)

	node, err := registry.NewNodeOfKind("mikrotik_chr")
	if err != nil {
		t.Fatalf("failed to create mikrotik_chr node: %v", err)
	}
	if _, ok := node.(*mikrotikCHR); !ok {
		t.Fatalf("mikrotik_chr registered unexpected implementation %T", node)
	}
}

func TestInitDefaults(t *testing.T) {
	labDir := t.TempDir()
	n := newInitialized(t, &clabtypes.NodeConfig{
		ShortName:   "r1",
		LabDir:      labDir,
		Credentials: clabtypes.NodeCredentials{Username: "netops", Password: "pass word#1"},
	})

	if n.Cfg.Entrypoint != "/bin/sh /chr-launch.sh" {
		t.Errorf("Entrypoint = %q, want the launcher", n.Cfg.Entrypoint)
	}
	if n.Cfg.Cmd != "--hostname r1" {
		t.Errorf("Cmd = %q, want only the hostname (credentials travel as env)", n.Cfg.Cmd)
	}
	if n.Cfg.Env["USERNAME"] != "netops" || n.Cfg.Env["PASSWORD"] != "pass word#1" {
		t.Errorf("Env credentials = %q/%q, want netops/%q",
			n.Cfg.Env["USERNAME"], n.Cfg.Env["PASSWORD"], "pass word#1")
	}

	for _, want := range []string{
		filepath.Join(labDir, "ftpboot") + ":/ftpboot",
		filepath.Join(labDir, "chr-launch.sh") + ":/chr-launch.sh:ro",
	} {
		if !slices.Contains(n.Cfg.Binds, want) {
			t.Errorf("Binds = %v, want it to contain %q", n.Cfg.Binds, want)
		}
	}

	hc := n.Cfg.Healthcheck
	if hc == nil || !slices.Equal(hc.Test, []string{"CMD-SHELL", "test -f /.chr-launch-ready"}) {
		t.Errorf("Healthcheck = %+v, want the launcher's ready file check", hc)
	}

	if n.HostRequirements.VirtRequired {
		t.Error("VirtRequired = true, want false: the image falls back to TCG without KVM")
	}
}

func TestInitKeepsUserSettings(t *testing.T) {
	userHC := &clabtypes.HealthcheckConfig{Test: []string{"CMD", "true"}}
	n := newInitialized(t, &clabtypes.NodeConfig{
		ShortName:   "r1",
		LabDir:      t.TempDir(),
		Entrypoint:  "/start.sh",
		Healthcheck: userHC,
		Env:         map[string]string{"MEM": "1024", "PASSWORD": "override"},
	})

	if n.Cfg.Entrypoint != "/start.sh" {
		t.Errorf("Entrypoint = %q, want the user's", n.Cfg.Entrypoint)
	}
	if n.Cfg.Healthcheck != userHC {
		t.Errorf("Healthcheck = %+v, want the user's", n.Cfg.Healthcheck)
	}
	if n.Cfg.Env["MEM"] != "1024" || n.Cfg.Env["PASSWORD"] != "override" {
		t.Errorf("Env = %v, want the user's MEM and PASSWORD kept", n.Cfg.Env)
	}
}

func TestPreDeployWritesLauncherAndStartupConfig(t *testing.T) {
	labDir := t.TempDir()
	startup := filepath.Join(t.TempDir(), "r1.rsc")
	rsc := "/ip address add address=10.0.0.1/30 interface=ether2\n"
	if err := os.WriteFile(startup, []byte(rsc), 0o600); err != nil {
		t.Fatal(err)
	}

	n := newInitialized(t, &clabtypes.NodeConfig{
		ShortName:     "r1",
		LongName:      "clab-test-r1",
		LabDir:        labDir,
		StartupConfig: startup,
	})

	if err := n.PreDeploy(context.Background(), &clabnodes.PreDeployParams{}); err != nil {
		t.Fatalf("PreDeploy failed: %v", err)
	}

	got, err := os.ReadFile(filepath.Join(labDir, "chr-launch.sh"))
	if err != nil {
		t.Fatalf("launcher not written: %v", err)
	}
	if !bytes.Equal(got, launcherScript) {
		t.Error("written launcher differs from the embedded chr-launch.sh")
	}
	if !bytes.HasPrefix(got, []byte("#!/bin/sh\n")) {
		t.Error("embedded launcher does not start with #!/bin/sh")
	}

	cfg, err := os.ReadFile(filepath.Join(labDir, "ftpboot", "config.auto.rsc"))
	if err != nil {
		t.Fatalf("startup config not written: %v", err)
	}
	if string(cfg) != rsc {
		t.Errorf("startup config = %q, want %q", cfg, rsc)
	}
}

func TestInterfaceParsing(t *testing.T) {
	tests := map[string]struct {
		goarch  string // defaults to amd64, so the result doesn't depend on the test host
		ifaces  []string
		want    []string
		wantErr bool
		errText string // when set, the error must contain it
	}{
		"routeros-names": {
			ifaces: []string{"ether2", "ether5", "ether13", "ether30", "ether33", "ether64"},
			want:   []string{"eth1", "eth4", "eth12", "eth29", "eth32", "eth63"},
		},
		"eth-names": {
			ifaces: []string{"eth1", "eth3", "eth63"},
			want:   []string{"eth1", "eth3", "eth63"},
		},
		"mgmt-ether1": {ifaces: []string{"ether1"}, wantErr: true},
		"ether-overflow": {
			ifaces:  []string{"ether65"},
			wantErr: true,
			errText: `interface "ether65" (eth64) exceeds the maximum data NIC index 63 on amd64 (eth63 / ether64)`,
		},
		"ether300": {ifaces: []string{"ether300"}, wantErr: true, errText: "exceeds the maximum"},
		"eth-overflow": {
			ifaces:  []string{"eth64"},
			wantErr: true,
			errText: `interface "eth64" exceeds the maximum`,
		},
		"eth300": {ifaces: []string{"eth300"}, wantErr: true, errText: "exceeds the maximum"},
		"integer-overflow": {
			ifaces:  []string{"eth999999999999999999999999"},
			wantErr: true,
			errText: "exceeds the maximum",
		},
		// VMInterfaceRegexp is not anchored at the start, so this passes the parent check.
		"malformed": {
			ifaces:  []string{"xeth5"},
			wantErr: true,
			errText: "cannot parse interface index",
		},
		"duplicate": {ifaces: []string{"eth1", "eth1"}, wantErr: true},
		"arm64-limit": {
			goarch: "arm64",
			ifaces: []string{"ether2", "ether30"},
			want:   []string{"eth1", "eth29"},
		},
		"arm64-overflow": {
			goarch:  "arm64",
			ifaces:  []string{"ether31"},
			wantErr: true,
			errText: `interface "ether31" (eth30) exceeds the maximum data NIC index 29 on arm64 (eth29 / ether30)`,
		},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			n := newInitialized(t, &clabtypes.NodeConfig{ShortName: "r1", LabDir: t.TempDir()})
			n.goarch = "amd64"
			if tc.goarch != "" {
				n.goarch = tc.goarch
			}

			var err error
			for _, ifName := range tc.ifaces {
				ep := &clablinks.EndpointVeth{
					EndpointGeneric: clablinks.EndpointGeneric{IfaceName: ifName},
				}
				if err = n.AddEndpoint(ep); err != nil {
					break
				}
			}
			if err == nil {
				err = n.CheckInterfaceName()
			}

			if tc.wantErr {
				if err == nil {
					t.Fatalf("interfaces %v: want an error, got none", tc.ifaces)
				}
				if !strings.Contains(err.Error(), tc.errText) {
					t.Errorf(
						"interfaces %v: error %q, want it to contain %q",
						tc.ifaces,
						err,
						tc.errText,
					)
				}
				return
			}
			if err != nil {
				t.Fatalf("interfaces %v: %v", tc.ifaces, err)
			}
			for i, ep := range n.Endpoints {
				if ep.GetIfaceName() != tc.want[i] {
					t.Errorf(
						"%q mapped to %q, want %q",
						tc.ifaces[i],
						ep.GetIfaceName(),
						tc.want[i],
					)
				}
			}
		})
	}
}

// exportedConfig represents a native-VRF node's compact export, including user
// VRFs, discovery lists and a community, plus the omitted defaults added by SaveConfig.
const exportedConfig = `# by RouterOS 7.25
/interface bridge
add name=lo0
/interface ethernet
set [ find default-name=ether1 ] disable-running-check=no
set [ find default-name=ether2 ] disable-running-check=no
/ip vrf
add comment=clab-mgmt interfaces=ether1 name=clab-mgmt
add interfaces=none name="user vrf"
/ip address
add address=172.20.20.4/24 comment=clab-mgmt interface=ether1 network=\
    172.20.20.0
add address=10.0.0.2/30 interface=ether2 network=10.0.0.0
add address=2.2.2.2 interface=lo0 network=2.2.2.2
/ip dhcp-client
add disabled=yes interface=ether1 name=client1
/ip route
add comment=clab-mgmt dst-address=0.0.0.0/0 gateway=172.20.20.1@clab-mgmt \
    routing-table=clab-mgmt
add dst-address=0.0.0.0/0 gateway=10.0.0.1
/ipv6 route
add comment=clab-mgmt dst-address=::/0 gateway=3fff:172:20:20::1@clab-mgmt \
    routing-table=clab-mgmt
/ipv6 address
add address=3fff:172:20:20::4 advertise=no comment=clab-mgmt interface=ether1
/ipv6 nd
add interface=ether1 ra-lifetime=none
/interface list
add comment=clab-mgmt name=clab-management
add comment=clab-mgmt exclude=clab-management include=static name=clab-discovery
add include=static name="data ports"
/interface list member
add comment=clab-mgmt interface=ether1 list=clab-management
/ip service
set ssh vrf=clab-mgmt
set www vrf=clab-mgmt
set api disabled=yes vrf="user vrf"
/snmp community
add addresses=10.0.0.0/30 name=save-check
/system identity
set name=r2
/ip service set [find where name=winbox dynamic=no] vrf=main
/snmp set vrf=main
/ip neighbor discovery-settings set discover-interface-list=static`

func TestFilterLauncherConfig(t *testing.T) {
	got := filterLauncherConfig(exportedConfig)

	// User service bindings to the clab-mgmt VRF stay; only tagged objects go.
	if strings.Contains(got, "comment=clab-mgmt") {
		t.Errorf("filtered config still contains a clab-mgmt object:\n%s", got)
	}
	for _, gone := range []string{
		"add disabled=yes interface=ether1 name=client1",
		"add interface=ether1 ra-lifetime=none",
		"172.20.20.4",
		"3fff:172:20:20::4",
	} {
		if strings.Contains(got, gone) {
			t.Errorf("filtered config still contains launcher line %q:\n%s", gone, got)
		}
	}

	for _, kept := range []string{
		"add address=10.0.0.2/30 interface=ether2 network=10.0.0.0",
		"add address=2.2.2.2 interface=lo0 network=2.2.2.2",
		"add dst-address=0.0.0.0/0 gateway=10.0.0.1",
		"add name=lo0",
		"set name=r2",
		`add include=static name="data ports"`,
		"/ip neighbor discovery-settings set discover-interface-list=static",
		"/ip vrf",
		`add interfaces=none name="user vrf"`,
		"set ssh vrf=clab-mgmt",
		"set www vrf=clab-mgmt",
		`set api disabled=yes vrf="user vrf"`,
		"add addresses=10.0.0.0/30 name=save-check",
		"/ip service set [find where name=winbox dynamic=no] vrf=main",
		"/snmp set vrf=main",
	} {
		if !strings.Contains(got, kept) {
			t.Errorf("filtered config lost user line %q:\n%s", kept, got)
		}
	}
}

func TestFilterLauncherConfigContinuationLines(t *testing.T) {
	in := "/ip route\n" +
		"add comment=clab-mgmt dst-address=0.0.0.0/0 \\\n" +
		"    gateway=198.18.255.2 routing-table=clab-mgmt\n" +
		"add dst-address=10.9.0.0/16 gateway=10.0.0.2 \\\n" +
		"    routing-table=main\n"

	got := filterLauncherConfig(in)

	if strings.Contains(got, "198.18.255.2") {
		t.Errorf("wrapped launcher route kept:\n%s", got)
	}
	if !strings.Contains(
		got,
		"add dst-address=10.9.0.0/16 gateway=10.0.0.2 \\\n    routing-table=main",
	) {
		t.Errorf("wrapped user route lost or reflowed:\n%s", got)
	}
}

func TestFilterLauncherConfigEscapedBackslash(t *testing.T) {
	// A value ending in a literal backslash is exported as `\\`: that line is complete and
	// must not swallow the launcher line after it.
	in := "/ip address\n" +
		"add address=10.9.9.1/24 interface=ether2 network=10.9.9.0 comment=path\\\\\n" +
		"add address=172.20.20.3/24 comment=clab-mgmt interface=ether1 network=\\\n" +
		"    172.20.20.0\n"

	got := filterLauncherConfig(in)

	if !strings.Contains(
		got,
		"add address=10.9.9.1/24 interface=ether2 network=10.9.9.0 comment=path",
	) {
		t.Errorf("user address ending in an escaped backslash was dropped:\n%s", got)
	}
	if strings.Contains(got, "clab-mgmt") {
		t.Errorf("launcher address kept:\n%s", got)
	}
}

func TestContinues(t *testing.T) {
	for line, want := range map[string]bool{
		`add a=b`:     false,
		`add a=b \`:   true,
		`add a=b\\`:   false,
		`add a=b\\ \`: true,
		`add a=b\\\`:  true,
		`add a=b\\\\`: false,
	} {
		if got := continues(line); got != want {
			t.Errorf("continues(%q) = %v, want %v", line, got, want)
		}
	}
}

func TestHealthcheckStartPeriod(t *testing.T) {
	tests := map[string]struct {
		env  map[string]string
		want int
	}{
		"defaults": {env: nil, want: 60 + 4*300 + 90 + 180},
		"overrides": {
			env:  map[string]string{"CHR_INTF_WAIT": "10", "CHR_BOOT_WAIT": "100"},
			want: 10 + 4*100 + 90 + 180,
		},
		"invalid": {
			env:  map[string]string{"CHR_INTF_WAIT": "x", "CHR_BOOT_WAIT": "-5"},
			want: 60 + 4*300 + 90 + 180,
		},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			n := newInitialized(
				t,
				&clabtypes.NodeConfig{ShortName: "r1", LabDir: t.TempDir(), Env: tc.env},
			)
			if got := n.Cfg.Healthcheck.StartPeriod; got != tc.want {
				t.Errorf("StartPeriod = %d, want %d", got, tc.want)
			}
		})
	}
}

func TestFilterLauncherConfigDefaultKeymatProvider(t *testing.T) {
	// Verbatim from a second /export on an otherwise unconfigured CHR 7.24.5.
	placeholder := "add disabled=yes key-size=0 name=default qkd-cache-size=0 qkd-certificate=*0 \\\n    type=qkd"
	userProvider := "add disabled=yes name=custom type=qkd"
	configuredDefault := "add disabled=yes key-size=0 name=default qkd-address=192.0.2.1 qkd-cache-size=0 qkd-certificate=*0 type=qkd"
	cases := []struct {
		name  string
		entry string
		want  string
	}{
		{
			name:  "empty factory placeholder",
			entry: placeholder,
			want:  "",
		},
		{
			name:  "unfinished custom provider continuation",
			entry: userProvider + ` \`,
			want:  "/system keymat-provider\n" + userProvider + ` \`,
		},
		{
			name:  "custom provider",
			entry: userProvider,
			want:  "/system keymat-provider\n" + userProvider,
		},
		{
			name:  "configured default provider",
			entry: configuredDefault,
			want:  "/system keymat-provider\n" + configuredDefault,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := filterLauncherConfig("/system keymat-provider\n" + tc.entry)
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Errorf("filterLauncherConfig() mismatch (-want +got):\n%s", diff)
			}
		})
	}
}
