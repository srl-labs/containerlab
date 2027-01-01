package linux

import (
	"context"
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	clablinks "github.com/srl-labs/containerlab/links"
	clabmocksmockruntime "github.com/srl-labs/containerlab/mocks/mockruntime"
	clabnodes "github.com/srl-labs/containerlab/nodes"
	clabruntime "github.com/srl-labs/containerlab/runtime"
	clabtypes "github.com/srl-labs/containerlab/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/vishvananda/netlink"
	"go.uber.org/mock/gomock"
)

// linuxNode builds a linux node the way the topology loader does: the kind-specific config of
// the node definition is decoded into cfg.KindSpecificConfig before Init.
func linuxNode(t *testing.T, cfg *clabtypes.NodeConfig, startupConfigPath string) *linux {
	t.Helper()

	if cfg.Sysctls == nil {
		cfg.Sysctls = map[string]string{}
	}

	kc := &KindSpecificConfig{StartupConfigPath: startupConfigPath}
	cfg.KindSpecificConfig = kc

	n := &linux{}
	require.NoError(t, n.Init(cfg))

	return n
}

// writeTemplate writes a startup-config template file and returns its path.
func writeTemplate(t *testing.T, content string) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), "app.json.tmpl")
	require.NoError(t, os.WriteFile(path, []byte(content), 0o644))

	return path
}

func TestMountStartupConfig(t *testing.T) {
	ctx := context.Background()

	t.Run("does nothing without a mount path", func(t *testing.T) {
		n := linuxNode(t, &clabtypes.NodeConfig{
			ShortName: "app1",
			Kind:      "linux",
		}, "")

		require.NoError(t, n.mountStartupConfig(ctx))
		assert.Empty(t, n.Cfg.Binds)
	})

	t.Run("renders the template and mounts it read-only", func(t *testing.T) {
		dir := t.TempDir()
		n := linuxNode(t, &clabtypes.NodeConfig{
			ShortName:     "app1",
			Kind:          "linux",
			LabDir:        dir,
			StartupConfig: writeTemplate(t, `{"name":"{{ .ShortName }}"}`),
		}, "/config/app.json")

		require.NoError(t, n.mountStartupConfig(ctx))

		rendered, err := os.ReadFile(filepath.Join(dir, startupConfigFileName))
		require.NoError(t, err)
		assert.Equal(t, `{"name":"app1"}`, string(rendered))
		assert.Equal(t, []string{
			filepath.Join(dir, startupConfigFileName) + ":/config/app.json:ro",
		}, n.Cfg.Binds)
	})

	t.Run("renders into a lab directory that does not exist yet", func(t *testing.T) {
		// A fresh deploy creates only the lab root; nothing creates the node directory for a
		// linux node, and a node without a startup-config never needs one.
		dir := filepath.Join(t.TempDir(), "clab-lab", "app1")

		n := linuxNode(t, &clabtypes.NodeConfig{
			ShortName:     "app1",
			Kind:          "linux",
			LabDir:        dir,
			StartupConfig: writeTemplate(t, `{"name":"{{ .ShortName }}"}`),
		}, "/config/app.json")

		require.NoError(t, n.mountStartupConfig(ctx))

		rendered, err := os.ReadFile(filepath.Join(dir, startupConfigFileName))
		require.NoError(t, err)
		assert.Equal(t, `{"name":"app1"}`, string(rendered))
	})

	t.Run("keeps an existing rendered file unless enforced", func(t *testing.T) {
		dir := t.TempDir()
		require.NoError(t, os.WriteFile(
			filepath.Join(dir, startupConfigFileName), []byte("kept"), 0o644))

		n := linuxNode(t, &clabtypes.NodeConfig{
			ShortName:     "app1",
			Kind:          "linux",
			LabDir:        dir,
			StartupConfig: writeTemplate(t, `{"name":"{{ .ShortName }}"}`),
		}, "/config/app.json")

		require.NoError(t, n.mountStartupConfig(ctx))

		rendered, err := os.ReadFile(filepath.Join(dir, startupConfigFileName))
		require.NoError(t, err)
		assert.Equal(t, "kept", string(rendered))
	})

	t.Run("re-renders an existing file when enforced", func(t *testing.T) {
		dir := t.TempDir()
		require.NoError(t, os.WriteFile(
			filepath.Join(dir, startupConfigFileName), []byte("stale"), 0o644))

		n := linuxNode(t, &clabtypes.NodeConfig{
			ShortName:            "app1",
			Kind:                 "linux",
			LabDir:               dir,
			StartupConfig:        writeTemplate(t, `{"name":"{{ .ShortName }}"}`),
			EnforceStartupConfig: true,
		}, "/config/app.json")

		require.NoError(t, n.mountStartupConfig(ctx))

		rendered, err := os.ReadFile(filepath.Join(dir, startupConfigFileName))
		require.NoError(t, err)
		assert.Equal(t, `{"name":"app1"}`, string(rendered))
	})

	t.Run("mounting twice keeps a single bind", func(t *testing.T) {
		dir := t.TempDir()
		n := linuxNode(t, &clabtypes.NodeConfig{
			ShortName:     "app1",
			Kind:          "linux",
			LabDir:        dir,
			StartupConfig: writeTemplate(t, `{"name":"{{ .ShortName }}"}`),
		}, "/config/app.json")

		require.NoError(t, n.mountStartupConfig(ctx))
		require.NoError(t, n.mountStartupConfig(ctx))

		assert.Len(t, n.Cfg.Binds, 1)
	})
}

func TestLinuxStartupConfigPathRejected(t *testing.T) {
	tests := map[string]struct {
		startupConfigPath     string
		startupConfig         string
		suppressStartupConfig bool
		binds                 []string
		wantErr               string
	}{
		"relative path": {
			startupConfigPath: "config/app.json",
			startupConfig:     "unused.tmpl",
			wantErr:           "must be an absolute path inside the container",
		},
		"no startup-config": {
			startupConfigPath: "/config/app.json",
			wantErr:           "startup-config-path needs a startup-config",
		},
		"suppressed startup-config": {
			startupConfigPath:     "/config/app.json",
			startupConfig:         "unused.tmpl",
			suppressStartupConfig: true,
			wantErr:               "suppress-startup-config does not generate",
		},
		"destination already bound": {
			startupConfigPath: "/config/app.json",
			startupConfig:     "unused.tmpl",
			binds:             []string{"/tmp/app.json:/config/app.json"},
			wantErr:           "is already a bind destination",
		},
		"destination bound by a directory": {
			startupConfigPath: "/config",
			startupConfig:     "unused.tmpl",
			binds:             []string{"/tmp/config:/config"},
			wantErr:           "is already a bind destination",
		},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			n := &linux{}
			err := n.Init(&clabtypes.NodeConfig{
				ShortName:             "app1",
				Kind:                  "linux",
				LabDir:                t.TempDir(),
				StartupConfig:         tc.startupConfig,
				SuppressStartupConfig: tc.suppressStartupConfig,
				Binds:                 tc.binds,
				Sysctls:               map[string]string{},
				KindSpecificConfig: &KindSpecificConfig{
					StartupConfigPath: tc.startupConfigPath,
				},
			})
			require.Error(t, err)
			assert.ErrorContains(t, err, tc.wantErr)
		})
	}
}

// A bind whose container path differs from the mount point is not a conflict.
func TestLinuxStartupConfigPathAcceptsOtherBinds(t *testing.T) {
	n := linuxNode(t, &clabtypes.NodeConfig{
		ShortName:     "app1",
		Kind:          "linux",
		LabDir:        t.TempDir(),
		StartupConfig: writeTemplate(t, "{}"),
		Binds:         []string{"/tmp/config:/etc/app", "/tmp/app.json:/config/app.json.bak"},
	}, "/config/app.json")

	require.NoError(t, n.verifyStartupConfigMount())
}

func TestBindDestination(t *testing.T) {
	tests := map[string]string{
		"/tmp/app.json:/config/app.json":    "/config/app.json",
		"/tmp/app.json:/config/app.json:ro": "/config/app.json",
		"/tmp/config:/config:rw,z":          "/config",
		"named-volume:/config":              "/config",
		"no-container-path":                 "",
		"":                                  "",
	}

	for bind, want := range tests {
		t.Run(bind, func(t *testing.T) {
			assert.Equal(t, want, bindDestination(bind))
		})
	}
}

func TestLinuxLinkApplyMode(t *testing.T) {
	if got := (&linux{}).LinkApplyMode(context.Background()); got != clabnodes.LinkApplyModeLive {
		t.Fatalf("LinkApplyMode() = %q, want %q", got, clabnodes.LinkApplyModeLive)
	}
}

func TestPlanLinkIPChanges(t *testing.T) {
	v4Old := netip.MustParsePrefix("192.168.0.1/24")
	v4New := netip.MustParsePrefix("192.168.1.1/24")
	v6Old := netip.MustParsePrefix("2001:db8::1/64")
	v6New := netip.MustParsePrefix("2001:db8:1::1/64")

	endpoints := []clablinks.Endpoint{
		// unchanged IPv4, changed IPv6
		clablinks.NewEndpointVeth(
			&clablinks.EndpointGeneric{IfaceName: "eth1", IPv4: v4Old, IPv6: v6New},
		),
		// IPv4 removed, IPv6 unset
		clablinks.NewEndpointVeth(&clablinks.EndpointGeneric{IfaceName: "eth2"}),
		// newly added IPv4 only
		clablinks.NewEndpointVeth(&clablinks.EndpointGeneric{IfaceName: "eth3", IPv4: v4New}),
		// no previous or desired IPs -> omitted
		clablinks.NewEndpointVeth(&clablinks.EndpointGeneric{IfaceName: "eth4"}),
	}

	prev := map[string]clablinks.EndpointIPs{
		"eth1": {IPv4: v4Old, IPv6: v6Old},
		"eth2": {IPv4: v4Old},
	}

	ops := planLinkIPChanges(endpoints, prev)
	require.Len(t, ops, 3)

	assert.Equal(t, linkIPOp{
		iface: "eth1",
		del:   []netip.Prefix{v6Old},
		add:   []netip.Prefix{v4Old, v6New},
	}, ops[0])

	assert.Equal(t, linkIPOp{
		iface: "eth2",
		del:   []netip.Prefix{v4Old},
	}, ops[1])

	assert.Equal(t, linkIPOp{
		iface: "eth3",
		add:   []netip.Prefix{v4New},
	}, ops[2])
}

func TestPrefixToNetlinkAddr(t *testing.T) {
	tests := []string{
		"192.168.0.1/24",
		"10.0.0.1/31",
		"10.0.0.1/32",
		"2001:db8::1/64",
		"2001:db8::1/127",
		"2001:db8::1/128",
	}

	for _, cidr := range tests {
		p := netip.MustParsePrefix(cidr)
		addr := prefixToNetlinkAddr(p)
		require.NotNil(t, addr)
		require.NotNil(t, addr.IPNet)
		assert.Equal(t, cidr, addr.IPNet.String())
	}
}

func TestReconcileLinkIPsNoOpWithoutDeclaredIPs(t *testing.T) {
	n := &linux{}
	require.NoError(t, n.Init(&clabtypes.NodeConfig{
		ShortName: "l1",
		LongName:  "clab-test-l1",
		Kind:      "linux",
		Sysctls:   map[string]string{},
	}))
	require.NoError(
		t,
		n.AddEndpoint(clablinks.NewEndpointVeth(&clablinks.EndpointGeneric{IfaceName: "eth1"})),
	)

	// Must return nil without attempting to open a container netns.
	require.NoError(t, n.ReconcileLinkIPs(context.Background(), nil))
}

func TestApplyLinkIPOps(t *testing.T) {
	v4Old := netip.MustParsePrefix("192.168.0.1/24")
	v4New := netip.MustParsePrefix("192.168.1.1/24")
	v6New := netip.MustParsePrefix("2001:db8::1/64")

	t.Run("applies deletes and replaces and skips missing interfaces", func(t *testing.T) {
		var deleted, added []string
		nl := linkNetlinkOps{
			linkByName: func(name string) (netlink.Link, error) {
				if name == "eth2" {
					return nil, netlink.LinkNotFoundError{}
				}
				return &netlink.Dummy{LinkAttrs: netlink.LinkAttrs{Name: name}}, nil
			},
			addrDel: func(_ netlink.Link, addr *netlink.Addr) error {
				deleted = append(deleted, addr.IPNet.String())
				if addr.IPNet.String() == v4New.String() {
					return syscall.EADDRNOTAVAIL
				}
				return nil
			},
			addrReplace: func(_ netlink.Link, addr *netlink.Addr) error {
				added = append(added, addr.IPNet.String())
				return nil
			},
		}

		ops := []linkIPOp{
			{iface: "eth1", del: []netip.Prefix{v4Old, v4New}, add: []netip.Prefix{v4New, v6New}},
			{iface: "eth2", add: []netip.Prefix{v4New}},
		}

		require.NoError(t, applyLinkIPOps(context.Background(), "l1", ops, nl))
		assert.Equal(t, []string{v4Old.String(), v4New.String()}, deleted)
		assert.Equal(t, []string{v4New.String(), v6New.String()}, added)
	})

	t.Run("collects lookup, delete, and replace errors", func(t *testing.T) {
		nl := linkNetlinkOps{
			linkByName: func(name string) (netlink.Link, error) {
				if name == "eth0" {
					return nil, errors.New("netlink broken")
				}
				return &netlink.Dummy{LinkAttrs: netlink.LinkAttrs{Name: name}}, nil
			},
			addrDel: func(netlink.Link, *netlink.Addr) error {
				return syscall.EPERM
			},
			addrReplace: func(netlink.Link, *netlink.Addr) error {
				return syscall.EINVAL
			},
		}

		ops := []linkIPOp{
			{iface: "eth0", add: []netip.Prefix{v4New}},
			{iface: "eth1", del: []netip.Prefix{v4Old}, add: []netip.Prefix{v4New}},
		}

		err := applyLinkIPOps(context.Background(), "l1", ops, nl)
		require.Error(t, err)
		assert.ErrorContains(t, err, `interface "eth0" lookup failed`)
		assert.ErrorContains(t, err, `delete address 192.168.0.1/24`)
		assert.ErrorContains(t, err, `set address 192.168.1.1/24`)
	})
}

func TestLinuxPostDeployAndRestoreEndpoints(t *testing.T) {
	ctx := context.Background()

	t.Run("PostDeploy and RestoreEndpoints succeed with no declared IPs", func(t *testing.T) {
		n := &linux{}
		require.NoError(t, n.Init(&clabtypes.NodeConfig{
			ShortName:   "l1",
			LongName:    "clab-test-l1",
			Kind:        "linux",
			NetworkMode: "host",
			Sysctls:     map[string]string{},
		}))

		require.NoError(t, n.PostDeploy(ctx, nil))
		require.NoError(t, n.RestoreEndpoints(ctx))
	})

	t.Run("RestoreEndpoints propagates ReconcileLinkIPs ExecFunction error", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		rt := clabmocksmockruntime.NewMockContainerRuntime(ctrl)
		rt.EXPECT().GetContainerStatus(ctx, "clab-test-l2").Return(clabruntime.NotFound)

		n := &linux{}
		require.NoError(t, n.Init(&clabtypes.NodeConfig{
			ShortName: "l2",
			LongName:  "clab-test-l2",
			Kind:      "linux",
			Sysctls:   map[string]string{},
		}, clabnodes.WithRuntime(rt)))
		require.NoError(t, n.AddEndpoint(clablinks.NewEndpointVeth(&clablinks.EndpointGeneric{
			IfaceName: "eth1",
			IPv4:      netip.MustParsePrefix("10.0.0.1/24"),
		})))

		err := n.RestoreEndpoints(ctx)
		require.Error(t, err)
		assert.ErrorContains(t, err, "status=NotFound")
	})
}
