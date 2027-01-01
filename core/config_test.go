// Copyright 2020 Nokia
// Licensed under the BSD 3-Clause License.
// SPDX-License-Identifier: BSD-3-Clause

package core

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	clabconstants "github.com/srl-labs/containerlab/constants"
	clablinks "github.com/srl-labs/containerlab/links"
	clabmocksmockruntime "github.com/srl-labs/containerlab/mocks/mockruntime"
	clabnodes "github.com/srl-labs/containerlab/nodes"
	clabnodesceos "github.com/srl-labs/containerlab/nodes/ceos"
	clabruntime "github.com/srl-labs/containerlab/runtime"
	clabruntimedocker "github.com/srl-labs/containerlab/runtime/docker"
	clabtypes "github.com/srl-labs/containerlab/types"
	clabutils "github.com/srl-labs/containerlab/utils"
	"github.com/stretchr/testify/assert"
	"go.uber.org/mock/gomock"
)

func TestLicenseInit(t *testing.T) {
	tests := map[string]struct {
		got  string
		want string
	}{
		"node_license": {
			got:  "test_data/topo1.yml",
			want: "node1.lic",
		},
		"kind_license": {
			got:  "test_data/topo2.yml",
			want: "kind.lic",
		},
		"default_license": {
			got:  "test_data/topo3.yml",
			want: "default.lic",
		},
		"kind_overwrite": {
			got:  "test_data/topo4.yml",
			want: "node1.lic",
		},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			opts := []ClabOption{
				WithTopoPath(tc.got, nil),
			}

			c, err := NewContainerLab(opts...)
			if err != nil {
				t.Fatal(err)
			}

			if filepath.Base(c.Nodes["node1"].Config().License) != tc.want {
				t.Fatalf("wanted '%s' got '%s'", tc.want, c.Nodes["node1"].Config().License)
			}
		})
	}
}

func TestBindsInit(t *testing.T) {
	tests := map[string]struct {
		got  string
		want []string
	}{
		"node_single_bind": {
			got:  "test_data/topo1.yml",
			want: []string{"node1.lic:/dst"},
		},
		"node_many_binds": {
			got: "test_data/topo2.yml",
			want: []string{
				"node1.lic:/dst1",
				"kind.lic:/dst2",
				"${PWD}/test_data/clab-topo2/node1/node1:/somefile",
			},
		},
		"kind_and_node_binds": {
			got:  "test_data/topo5.yml",
			want: []string{"kind.lic:/dst", "node1.lic:/dst2"},
		},
		"default_binds": {
			got:  "test_data/topo3.yml",
			want: []string{"default.lic:/dst"},
		},
		"default_and_kind_and_node_binds": {
			got:  "test_data/topo4.yml",
			want: []string{"node1.lic:/dst1", "kind.lic:/dst2", "default.lic:/dst3"},
		},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			opts := []ClabOption{
				WithTopoPath(tc.got, nil),
			}

			c, err := NewContainerLab(opts...)
			if err != nil {
				t.Fatal(err)
			}

			binds := c.Nodes["node1"].Config().Binds

			// expand env vars in bind paths, this is done during topology file load by clab
			clabutils.ExpandEnvVarsInStrSlice(tc.want)

			// resolve wanted paths as the binds paths are resolved as part of the c.ParseTopology
			err = c.resolveBindPaths(tc.want, c.Nodes["node1"].Config().LabDir)
			if err != nil {
				t.Error(err)
			}

			for _, b := range tc.want {
				if !slices.Contains(binds, b) {
					t.Errorf("bind %q is not found in resulting binds %q", b, binds)
				}
			}
		})
	}
}

func TestGeneratedCABindDirectory(t *testing.T) {
	tests := map[string]struct {
		bind    string
		wantErr bool
	}{
		"generated_ca_directory": {
			bind: "__clabDir__/.tls/ca:/etc/ca:ro",
		},
		"generated_ca_file": {
			bind:    "__clabDir__/.tls/ca/ca.pem:/etc/ca.pem:ro",
			wantErr: true,
		},
		"missing_bind": {
			bind:    "__clabDir__/missing:/etc/missing:ro",
			wantErr: true,
		},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			tempDir := t.TempDir()
			topoFile := filepath.Join(tempDir, "topology.clab.yml")
			topo := fmt.Sprintf(`name: %s
topology:
  nodes:
    node1:
      kind: linux
      image: alpine:3
      binds:
        - %s
`, name, tc.bind)
			if err := os.WriteFile(topoFile, []byte(topo), 0o600); err != nil {
				t.Fatal(err)
			}

			c, err := NewContainerLab(WithTopoPath(topoFile, nil))
			if tc.wantErr {
				if err == nil {
					t.Fatal("expected bind path validation to fail")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}

			caDir := c.TopoPaths.CABaseDir()
			if _, err := os.Stat(caDir); err == nil {
				t.Fatalf("CA directory %q was created before deployment", caDir)
			} else if !os.IsNotExist(err) {
				t.Fatalf("failed checking CA directory %q: %v", caDir, err)
			}

			c.prepareLabDirectory(context.Background(), true)
			if err := c.createPlaceholderArtifacts(); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(caDir); err != nil {
				t.Fatalf("CA directory %q was not created during deployment preparation: %v",
					caDir, err)
			}

			wantBind := caDir + ":/etc/ca:ro"
			if !slices.Contains(c.Nodes["node1"].Config().Binds, wantBind) {
				t.Fatalf("CA directory bind %q was not found in resulting binds %q",
					wantBind, c.Nodes["node1"].Config().Binds)
			}
		})
	}
}

func TestTypeInit(t *testing.T) {
	tests := map[string]struct {
		got  string
		node string
		want string
	}{
		"undefined_type_returns_default": {
			got:  "test_data/topo1.yml",
			node: "node2",
			want: "ixr-d2l",
		},
		"node_type_override_kind_type": {
			got:  "test_data/topo2.yml",
			node: "node2",
			want: "ixr10",
		},
		"node_inherits_kind_type": {
			got:  "test_data/topo2.yml",
			node: "node1",
			want: "ixrd2l",
		},
		"node_inherits_default_type": {
			got:  "test_data/topo3.yml",
			node: "node2",
			want: "ixrd2l",
		},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			opts := []ClabOption{
				WithTopoPath(tc.got, nil),
			}

			c, err := NewContainerLab(opts...)
			if err != nil {
				t.Fatal(err)
			}

			if !reflect.DeepEqual(c.Nodes[tc.node].Config().NodeType, tc.want) {
				t.Fatalf("wanted %q got %q", tc.want, c.Nodes[tc.node].Config().NodeType)
			}
		})
	}
}

func TestCreateNodeCfgPrivilegedByDefault(t *testing.T) {
	topoFile := filepath.Join(t.TempDir(), "test.clab.yml")
	if err := os.WriteFile(topoFile, []byte("name: test\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	topoPaths, err := clabtypes.NewTopoPaths(topoFile, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := topoPaths.SetLabDir(t.TempDir()); err != nil {
		t.Fatal(err)
	}

	registry := clabnodes.NewNodeRegistry()
	attributes := clabnodes.NewNodeRegistryEntryAttributes(nil, nil, nil).
		WithPrivilegedByDefault(false)
	if err := registry.Register([]string{"test"}, nil, attributes); err != nil {
		t.Fatal(err)
	}

	explicitlyPrivileged := true
	tests := []struct {
		name       string
		privileged *bool
		want       bool
	}{
		{name: "kind default"},
		{name: "topology override", privileged: &explicitlyPrivileged, want: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			topology := clabtypes.NewTopology()
			topology.Nodes["node1"] = &clabtypes.NodeDefinition{
				Kind:       "test",
				Privileged: tt.privileged,
			}
			prefix := "clab"
			c := &CLab{
				Config: &Config{
					Name:     "test",
					Prefix:   &prefix,
					Mgmt:     &clabtypes.MgmtNet{},
					Topology: topology,
				},
				Reg:       registry,
				TopoPaths: topoPaths,
			}

			cfg, err := c.createNodeCfg("node1", topology.Nodes["node1"], 0)
			if err != nil {
				t.Fatal(err)
			}
			if cfg.Privileged != tt.want {
				t.Fatalf("Privileged = %v, want %v", cfg.Privileged, tt.want)
			}
		})
	}
}

func TestResolvePidMode(t *testing.T) {
	tests := []struct {
		name    string
		prefix  string
		pidMode string
		want    string
	}{
		{
			name:    "topology node",
			prefix:  "clab",
			pidMode: "container:parent",
			want:    "container:clab-test-parent",
		},
		{
			name:    "topology node without prefix",
			pidMode: "container:parent",
			want:    "container:parent",
		},
		{
			name:    "topology node with lab name prefix",
			prefix:  "__lab-name",
			pidMode: "container:parent",
			want:    "container:test-parent",
		},
		{
			name:    "external container",
			prefix:  "clab",
			pidMode: "container:external",
			want:    "container:external",
		},
		{name: "host mode", prefix: "clab", pidMode: "host", want: "host"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			topology := clabtypes.NewTopology()
			topology.Nodes["parent"] = &clabtypes.NodeDefinition{}
			c := &CLab{
				Config: &Config{
					Name:     "test",
					Prefix:   &tt.prefix,
					Topology: topology,
				},
			}

			if got := c.resolvePidMode(tt.pidMode); got != tt.want {
				t.Fatalf("resolvePidMode() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestEnvInit(t *testing.T) {
	tests := map[string]struct {
		got    string
		node   string
		envvar map[string]string
		want   map[string]string
	}{
		"env_defined_at_node_level": {
			got:  "test_data/topo1.yml",
			node: "node1",
			want: map[string]string{
				"env1": "val1",
				"env2": "val2",
			},
		},
		"env_defined_at_kind_level": {
			got:  "test_data/topo2.yml",
			node: "node2",
			want: map[string]string{
				"env1": "val1",
			},
		},
		"env_defined_at_defaults_level": {
			got:  "test_data/topo3.yml",
			node: "node1",
			want: map[string]string{
				"env1": "val1",
			},
		},
		"env_defined_at_node_and_kind_and_default_level": {
			got:  "test_data/topo4.yml",
			node: "node1",
			want: map[string]string{
				"env1": "node",
				"env2": "kind",
				"env3": "global",
				"env4": "kind",
				"env5": "node",
			},
		},
		"expand_env_variables": {
			got:  "test_data/topo9.yml",
			node: "node1",
			envvar: map[string]string{
				"CONTAINERLAB_TEST_ENV5": "node",
			},
			want: map[string]string{
				"env1": "node",
				"env2": "kind",
				"env3": "global",
				"env4": "kind",
				"env5": "node",
			},
		},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			for k, v := range tc.envvar {
				os.Setenv(k, v)
				t.Cleanup(func() { os.Unsetenv(k) })
			}

			opts := []ClabOption{
				WithTopoPath(tc.got, nil),
			}

			c, err := NewContainerLab(opts...)
			if err != nil {
				t.Fatal(err)
			}

			env := c.Config.Topology.GetNodeEnv(tc.node)
			if !reflect.DeepEqual(env, tc.want) {
				t.Fatalf("wanted %q got %q", tc.want, env)
			}
		})
	}
}

func TestUserInit(t *testing.T) {
	tests := map[string]struct {
		got  string
		node string
		want string
	}{
		"user_defined_at_node_level": {
			got:  "test_data/topo1.yml",
			node: "node2",
			want: "custom",
		},
		"user_defined_at_kind_level": {
			got:  "test_data/topo2.yml",
			node: "node2",
			want: "customkind",
		},
		"user_defined_at_defaults_level": {
			got:  "test_data/topo3.yml",
			node: "node1",
			want: "customglobal",
		},
		"user_defined_at_node_and_kind_and_default_level": {
			got:  "test_data/topo4.yml",
			node: "node1",
			want: "customnode",
		},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			opts := []ClabOption{
				WithTopoPath(tc.got, nil),
			}

			c, err := NewContainerLab(opts...)
			if err != nil {
				t.Fatal(err)
			}

			user := c.Config.Topology.GetNodeUser(tc.node)
			if user != tc.want {
				t.Fatalf("wanted %q got %q", tc.want, user)
			}
		})
	}
}

func TestVerifyLinks(t *testing.T) {
	tests := map[string]struct {
		got  string
		want string
	}{
		"two_duplicated_links": {
			got:  "test_data/topo6.yml",
			want: "duplicate endpoint lin1:eth1\nduplicate endpoint lin1:eth1\nduplicate endpoint lin2:eth2\nduplicate endpoint lin2:eth2\nduplicate endpoint lin1:eth4\nduplicate endpoint lin1:eth4",
		},
		"no_duplicated_links": {
			got:  "test_data/topo1.yml",
			want: "",
		},
	}

	ctx := context.Background()

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			opts := []ClabOption{
				WithTopoPath(tc.got, nil),
				WithRuntime(clabruntimedocker.RuntimeName,
					&clabruntime.RuntimeConfig{
						VerifyLinkParams: clablinks.NewVerifyLinkParams(),
					},
				),
			}

			c, err := NewContainerLab(opts...)
			if err != nil {
				t.Fatal(err)
			}

			err = c.ResolveLinks()
			if err != nil {
				t.Fatal(err)
			}

			err = c.verifyLinks(ctx, clablinks.NewVerifyLinkParams())
			if err != nil && err.Error() != tc.want {
				t.Fatalf("wanted %q got %q", tc.want, err.Error())
			}

			if err == nil && tc.want != "" {
				t.Fatalf("wanted %q got nil", tc.want)
			}
		})
	}
}

func TestResolveLinksIsIdempotent(t *testing.T) {
	topoContent := []byte(`
name: resolve-links
topology:
  nodes:
    n1:
      kind: linux
      image: alpine:latest
    n2:
      kind: linux
      image: alpine:latest
  links:
    - endpoints: ["n1:eth1", "n2:eth1"]
`)

	topoFile := filepath.Join(t.TempDir(), "resolve-links.clab.yml")
	if err := os.WriteFile(topoFile, topoContent, 0o644); err != nil {
		t.Fatalf("failed to write topology file: %v", err)
	}

	c, err := NewContainerLab(WithTopoPath(topoFile, nil))
	if err != nil {
		t.Fatalf("failed to create lab: %v", err)
	}

	if err := c.ResolveLinks(); err != nil {
		t.Fatalf("first ResolveLinks() failed: %v", err)
	}
	if err := c.ResolveLinks(); err != nil {
		t.Fatalf("second ResolveLinks() failed: %v", err)
	}

	if got := len(c.Endpoints); got != 2 {
		t.Fatalf("endpoint count after repeated ResolveLinks() = %d, want 2", got)
	}
	for _, nodeName := range []string{"n1", "n2"} {
		if got := len(c.Nodes[nodeName].GetEndpoints()); got != 1 {
			t.Fatalf("%s endpoint count after repeated ResolveLinks() = %d, want 1", nodeName, got)
		}
	}
}

func TestResolveLinksWithKindSpecificConfig(t *testing.T) {
	const topology = `name: cumulus-breakout
topology:
  kinds:
    nvidia_cumulusvx:
      image: vrnetlab/nvidia_cumulus-vx:test
      port-count: 64
      breakouts:
        - port: 10..11
          channels: 4
        - port: 2
          channels: 2
  nodes:
    leaf1:
      kind: nvidia_cumulusvx
    leaf2:
      kind: nvidia_cumulusvx
      port-count: 8
      breakouts:
        - port: 1
          channels: 2
    host:
      kind: linux
      image: alpine:latest
  links:
    - endpoints: ["leaf1:swp10s3", "host:eth1"]
    - endpoints: ["leaf1:swp2s0", "host:eth2"]
    - endpoints: ["leaf2:swp1s1", "host:eth3"]
    - endpoints: ["leaf1:swp11s3", "host:eth4"]
`
	filename := filepath.Join(t.TempDir(), "cumulus.clab.yml")
	if err := os.WriteFile(filename, []byte(topology), 0o644); err != nil {
		t.Fatal(err)
	}
	c, err := NewContainerLab(WithTopoPath(filename, nil))
	if err != nil {
		t.Fatal(err)
	}
	// A repeated resolution must preserve both the inherited layout and aliases.
	for range 2 {
		if err := c.ResolveLinks(); err != nil {
			t.Fatal(err)
		}
		for name, want := range map[string][]string{
			"leaf1": {"eth70", "eth65", "eth74"},
			"leaf2": {"eth10"},
		} {
			n := c.Nodes[name]
			if err := n.CheckInterfaceName(); err != nil {
				t.Fatal(err)
			}
			eps := n.GetEndpoints()
			if len(eps) != len(want) {
				t.Fatalf("%s has %d endpoints, want %d", name, len(eps), len(want))
			}
			for i, ep := range eps {
				if ep.GetIfaceName() != want[i] {
					t.Errorf(
						"%s %s maps to %s, want %s",
						name,
						ep.GetIfaceAlias(),
						ep.GetIfaceName(),
						want[i],
					)
				}
			}
		}
	}
}

// TestMikrotikCHRPortSpeedsInheritance checks that port-speeds set in a group reaches every node
// of the group, and that a node's own port-speeds replaces the group's list as a whole.
func TestMikrotikCHRPortSpeedsInheritance(t *testing.T) {
	const topology = `name: chr-port-speeds
topology:
  groups:
    crs326-24g-2s:
      kind: mikrotik_chr
      image: mikrotik/chr:test
      port-speeds:
        - port: 2..3
          speed: 1000
        - port: 26..27
          speed: 10000
  nodes:
    access1:
      group: crs326-24g-2s
    access2:
      group: crs326-24g-2s
      port-speeds:
        - port: 2
          speed: 2500
    router:
      kind: mikrotik_chr
      image: mikrotik/chr:test
`
	filename := filepath.Join(t.TempDir(), "chr.clab.yml")
	if err := os.WriteFile(filename, []byte(topology), 0o644); err != nil {
		t.Fatal(err)
	}
	c, err := NewContainerLab(WithTopoPath(filename, nil))
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{
		"access1": "2:1000 3:1000 26:10000 27:10000",
		"access2": "2:2500",
		"router":  "",
	} {
		if got := c.Nodes[name].Config().Env["CHR_PORT_SPEEDS"]; got != want {
			t.Errorf("%s: CHR_PORT_SPEEDS = %q, want %q", name, got, want)
		}
	}
}

func TestLabelsInit(t *testing.T) {
	owner := os.Getenv("SUDO_USER")

	if owner == "" {
		owner = os.Getenv("USER")
	}

	tests := map[string]struct {
		got  string
		node string
		want map[string]string
	}{
		"only_default_labels": {
			got:  "test_data/topo1.yml",
			node: "node1",
			want: map[string]string{
				clabconstants.Containerlab: "topo1",
				clabconstants.NodeName:     "node1",
				clabconstants.LongName:     "clab-topo1-node1",
				clabconstants.NodeKind:     "nokia_srlinux",
				clabconstants.NodeType:     "ixr-d2l",
				clabconstants.NodeGroup:    "",
				clabconstants.NodeLabDir:   "./clab-topo1/node1",
				clabconstants.TopoFile:     "topo1.yml",
				clabconstants.Owner:        owner,
			},
		},
		"custom_node_label": {
			got:  "test_data/topo1.yml",
			node: "node2",
			want: map[string]string{
				clabconstants.Containerlab: "topo1",
				clabconstants.NodeName:     "node2",
				clabconstants.LongName:     "clab-topo1-node2",
				clabconstants.NodeKind:     "nokia_srlinux",
				clabconstants.NodeType:     "ixr-d2l",
				clabconstants.NodeGroup:    "",
				clabconstants.NodeLabDir:   "./clab-topo1/node2",
				clabconstants.TopoFile:     "topo1.yml",
				"node-label":               "value",
				clabconstants.Owner:        owner,
				"with-dollar-sign":         "some$value",
			},
		},
		"custom_kind_label": {
			got:  "test_data/topo2.yml",
			node: "node1",
			want: map[string]string{
				clabconstants.Containerlab: "topo2",
				clabconstants.NodeName:     "node1",
				clabconstants.LongName:     "clab-topo2-node1",
				clabconstants.NodeKind:     "nokia_srlinux",
				clabconstants.NodeType:     "ixrd2l",
				clabconstants.NodeGroup:    "",
				clabconstants.NodeLabDir:   "./clab-topo2/node1",
				clabconstants.TopoFile:     "topo2.yml",
				"kind-label":               "value",
				clabconstants.Owner:        owner,
			},
		},
		"custom_default_label": {
			got:  "test_data/topo3.yml",
			node: "node2",
			want: map[string]string{
				clabconstants.Containerlab: "topo3",
				clabconstants.NodeName:     "node2",
				clabconstants.LongName:     "clab-topo3-node2",
				clabconstants.NodeKind:     "nokia_srlinux",
				clabconstants.NodeType:     "ixrd2l",
				clabconstants.NodeGroup:    "",
				clabconstants.NodeLabDir:   "./clab-topo3/node2",
				clabconstants.TopoFile:     "topo3.yml",
				"default-label":            "value",
				clabconstants.Owner:        owner,
			},
		},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			opts := []ClabOption{
				WithTopoPath(tc.got, nil),
			}

			c, err := NewContainerLab(opts...)
			if err != nil {
				t.Fatal(err)
			}

			tc.want[clabconstants.NodeLabDir] = clabutils.ResolvePath(
				tc.want[clabconstants.NodeLabDir], c.TopoPaths.TopologyFileDir())
			tc.want[clabconstants.TopoFile] = clabutils.ResolvePath(
				tc.want[clabconstants.TopoFile], c.TopoPaths.TopologyFileDir())

			labels := c.Nodes[tc.node].Config().Labels

			if diff := cmp.Diff(tc.want, labels); diff != "" {
				t.Errorf("failed at '%s', labels mismatch (-want +got):\n%s", name, diff)
			}

			// test that labels were propagated to env vars as CLAB_LABEL_<label-name>:<label-value>
			env := c.Nodes[tc.node].Config().Env

			fmt.Printf("%v\n", env)

			for k, v := range tc.want {
				// sanitize label key to be used as an env key
				sk := clabutils.ToEnvKey(k)
				// fail if env vars map doesn't have env var with key CLAB_LABEL_<label-name> and
				// label value matches env value
				if val, exists := env["CLAB_LABEL_"+sk]; !exists || val != v {
					t.Errorf(
						"env var %q promoted from a label %q was not found",
						"CLAB_LABEL_"+sk,
						k,
					)
				}
			}
		})
	}
}

func TestVerifyRootNetNSLinks(t *testing.T) {
	tests := map[string]struct {
		topo      string
		wantError bool
	}{
		"dup rootnetns": {
			topo:      "test_data/topo7-dup-rootnetns.yml",
			wantError: true,
		},
		"topo1": {
			topo:      "test_data/topo1.yml",
			wantError: false,
		},
		"topo3": {
			topo:      "test_data/topo3.yml",
			wantError: false,
		},
		"topo4": {
			topo:      "test_data/topo4.yml",
			wantError: false,
		},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			opts := []ClabOption{
				WithTopoPath(tc.topo, nil),
			}

			c, err := NewContainerLab(opts...)
			if err != nil {
				t.Fatal(err)
			}

			err = c.ResolveLinks()
			if err != nil {
				t.Fatal(err)
			}

			err = c.verifyRootNetNSLinks()
			if tc.wantError {
				assert.Error(t, err)
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

func TestVerifyContainersUniqueness(t *testing.T) {
	tests := map[string]struct {
		mockResult struct {
			c []clabruntime.GenericContainer
			e error
		}
		topo      string
		wantError bool
	}{
		"no dups": {
			mockResult: struct {
				c []clabruntime.GenericContainer
				e error
			}{
				c: []clabruntime.GenericContainer{
					{
						Names:  []string{"some node"},
						Labels: map[string]string{},
					},
					{
						Names:  []string{"some other node"},
						Labels: map[string]string{},
					},
				},
				e: nil,
			},
			topo:      "test_data/topo1.yml",
			wantError: false,
		},
		"dups": {
			mockResult: struct {
				c []clabruntime.GenericContainer
				e error
			}{
				c: []clabruntime.GenericContainer{
					{
						Names:  []string{"clab-topo1-node1"},
						Labels: map[string]string{},
					},
					{
						Names:  []string{"somenode"},
						Labels: map[string]string{},
					},
				},
				e: nil,
			},
			wantError: true,
			topo:      "test_data/topo1.yml",
		},
		"ext-container": {
			mockResult: struct {
				c []clabruntime.GenericContainer
				e error
			}{
				c: []clabruntime.GenericContainer{
					{
						Names:  []string{"node1"},
						Labels: map[string]string{},
					},
					{
						Names:  []string{"somenode"},
						Labels: map[string]string{},
					},
				},
				e: nil,
			},
			wantError: false,
			topo:      "test_data/topo11-ext-cont.yaml",
		},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			// init Runtime Mock
			ctrl := gomock.NewController(t)
			rtName := "mock"

			opts := []ClabOption{
				WithTopoPath(tc.topo, nil),
			}

			c, err := NewContainerLab(opts...)
			if err != nil {
				t.Fatal(err)
			}

			// set mockRuntime parameters
			mockRuntime := clabmocksmockruntime.NewMockContainerRuntime(ctrl)
			c.Runtimes[rtName] = mockRuntime
			c.globalRuntimeName = rtName

			// prepare runtime result
			mockRuntime.EXPECT().
				ListContainers(gomock.Any(), gomock.Any()).
				AnyTimes().
				Return(tc.mockResult.c, tc.mockResult.e)

			ctx := context.Background()

			err = c.verifyContainersUniqueness(ctx)
			if tc.wantError {
				assert.Error(t, err)
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

func TestEnvFileInit(t *testing.T) {
	tests := map[string]struct {
		got  string
		node string
		want map[string]string
	}{
		"env-file_defined_at_node_and_default_1": {
			got:  "test_data/topo10.yml",
			node: "node1",
			want: map[string]string{
				"env1":     "val1",
				"env2":     "val2",
				"ENVFILE1": "SOMEOTHERDATA",
				"ENVFILE2": "THISANDTHAT",
			},
		},
		"env-file_defined_at_node_and_default_2": {
			got:  "test_data/topo10.yml",
			node: "node2",
			want: map[string]string{
				"ENVFILE1": "SOMEENVVARDATA",
				"ENVFILE2": "THISANDTHAT",
			},
		},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			opts := []ClabOption{
				WithTopoPath(tc.got, nil),
			}

			c, err := NewContainerLab(opts...)
			if err != nil {
				t.Fatal(err)
			}

			env := c.Nodes[tc.node].Config().Env
			// check all the want key/values are there
			for k, v := range tc.want {
				// check keys defined in tc.want exist and values are equal
				val, exists := env[k]
				if exists && val != v {
					t.Fatalf("wanted %q to be contained in env, but got %q", tc.want, env)
				}
			}
		})
	}
}

func TestSuppressConfigInit(t *testing.T) {
	tests := map[string]struct {
		got  string
		node string
		want bool
	}{
		"suppress_true": {
			got:  "test_data/topo12.yml",
			node: "node1",
			want: true,
		},
		"suppress_false": {
			got:  "test_data/topo12.yml",
			node: "node2",
			want: false,
		},
		"suppress_undef": {
			got:  "test_data/topo12.yml",
			node: "node3",
			want: false,
		},
		"topo_default": {
			got:  "test_data/topo12.yml",
			node: "node4",
			want: true,
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			opts := []ClabOption{
				WithTopoPath(tc.got, nil),
			}

			c, err := NewContainerLab(opts...)
			if err != nil {
				t.Fatal(err)
			}

			suppress := c.Nodes[tc.node].Config().SuppressStartupConfig
			if suppress != tc.want {
				t.Fatalf("wanted %v, got %v", tc.want, suppress)
			}
		})
	}
}

func TestStartupConfigInit(t *testing.T) {
	tests := map[string]struct {
		got  string
		node string
		want string
	}{
		"kinds_startup": {
			got:  "test_data/topo13.yml",
			node: "node1",
			want: "/test_data/configs/fabric/node1.cfg",
		},
		"node_startup": {
			got:  "test_data/topo14.yml",
			node: "node1",
			want: "/test_data/configs/fabric/node1.cfg",
		},
		"default_startup": {
			got:  "test_data/topo15.yml",
			node: "node1",
			want: "/test_data/configs/fabric/node1.cfg",
		},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			opts := []ClabOption{
				WithTopoPath(tc.got, nil),
			}

			c, err := NewContainerLab(opts...)
			if err != nil {
				t.Error(err)
			}

			cwd, _ := os.Getwd()
			if c.Nodes[tc.node].Config().StartupConfig != filepath.Join(cwd, tc.want) {
				t.Errorf("want startup-config %q got startup-config %q",
					filepath.Join(cwd, tc.want), c.Nodes[tc.node].Config().StartupConfig)
			}
		})
	}
}

func TestExecInit(t *testing.T) {
	tests := map[string]struct {
		got  string
		node string
		want []string
	}{
		"node_exec": {
			got:  "test_data/topo14.yml",
			node: "node1",
			want: []string{
				"echo \"Hello world\"",
				"echo \"Hello node node1 in clab-topo14\"",
			},
		},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			opts := []ClabOption{
				WithTopoPath(tc.got, nil),
			}

			c, err := NewContainerLab(opts...)
			if err != nil {
				t.Error(err)
			}

			if d := cmp.Diff(c.Nodes[tc.node].Config().Exec, tc.want); d != "" {
				t.Errorf("execs do not match %s", d)
			}
		})
	}
}

func TestStageExecMagicVarsInit(t *testing.T) {
	c, err := NewContainerLab(WithTopoPath("test_data/topo17.yml", nil))
	if err != nil {
		t.Fatal(err)
	}

	rawCommand := "echo __clabDir__ __clabLabName__ __clabNodeDir__ __clabNodeName__"
	if got := c.Config.Topology.Defaults.Stages.Create.Execs[0].Command; got != rawCommand {
		t.Fatalf("default stage exec command was modified: got %q", got)
	}

	for _, nodeName := range []string{"node1", "node2"} {
		nodeCfg := c.Nodes[nodeName].Config()
		wantCommand := fmt.Sprintf(
			"echo %s %s %s %s",
			c.TopoPaths.TopologyLabDir(),
			filepath.Base(c.TopoPaths.TopologyLabDir()),
			c.TopoPaths.NodeDir(nodeName),
			nodeName,
		)
		stages := map[string]*clabtypes.StageBase{
			"create":       &nodeCfg.Stages.Create.StageBase,
			"create-links": &nodeCfg.Stages.CreateLinks.StageBase,
			"configure":    &nodeCfg.Stages.Configure.StageBase,
			"healthy":      &nodeCfg.Stages.Healthy.StageBase,
			"exit":         &nodeCfg.Stages.Exit.StageBase,
		}

		for stageName, stage := range stages {
			if len(stage.Execs) != 1 {
				t.Fatalf("%s %s stage has %d execs, want 1", nodeName, stageName, len(stage.Execs))
			}
			if got := stage.Execs[0].Command; got != wantCommand {
				t.Errorf("%s %s stage command = %q, want %q", nodeName, stageName, got, wantCommand)
			}
			if got := stage.Execs[0].Target; got != clabtypes.CommandTargetHost {
				t.Errorf("%s %s stage target = %q, want %q",
					nodeName, stageName, got, clabtypes.CommandTargetHost)
			}
		}
	}
}

func TestKindSpecificConfigInit(t *testing.T) {
	tests := map[string]struct {
		got          string
		node         string
		wantCeosCopy []string
	}{
		"kind_specific_config_with_magic_vars": {
			got:  "test_data/topo14.yml",
			node: "node2",
			wantCeosCopy: []string{
				"ceos-configs/node2/ceos-config",
			},
		},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			opts := []ClabOption{
				WithTopoPath(tc.got, nil),
			}

			c, err := NewContainerLab(opts...)
			if err != nil {
				t.Fatal(err)
			}

			ceosCfg, ok := c.Nodes[tc.node].Config().KindSpecificConfig.(*clabnodesceos.KindSpecificConfig)
			if !ok {
				t.Fatal("kind-specific config is not of the arista_ceos kind")
			}

			if d := cmp.Diff(ceosCfg.CopyToFlash, tc.wantCeosCopy); d != "" {
				t.Errorf("copy-to-flash mismatch (-want +got):\n%s", d)
			}
		})
	}
}

func TestKindSpecificConfigMagicVarsAreNodeScoped(t *testing.T) {
	opts := []ClabOption{
		WithTopoPath("test_data/topo16.yml", nil),
	}

	c, err := NewContainerLab(opts...)
	if err != nil {
		t.Fatal(err)
	}

	tests := map[string]struct {
		node         string
		wantCeosCopy []string
	}{
		"node1": {
			node: "node1",
			wantCeosCopy: []string{
				"ceos-configs/node1/ceos-config",
			},
		},
		"node2": {
			node: "node2",
			wantCeosCopy: []string{
				"ceos-configs/node2/ceos-config",
			},
		},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			ceosCfg, ok := c.Nodes[tc.node].Config().KindSpecificConfig.(*clabnodesceos.KindSpecificConfig)
			if !ok {
				t.Fatal("kind-specific config is not of the arista_ceos kind")
			}

			if d := cmp.Diff(ceosCfg.CopyToFlash, tc.wantCeosCopy); d != "" {
				t.Errorf("copy-to-flash mismatch (-want +got):\n%s", d)
			}
		})
	}
}

func TestMagicVarReplacerWithoutNodeName(t *testing.T) {
	c, err := NewContainerLab(WithTopoPath("test_data/topo14.yml", nil))
	if err != nil {
		t.Fatal(err)
	}

	got := c.magicVarReplacer("").Replace(
		"lab=__clabLabName__,dir=__clabDir__,node=__clabNodeName__,nodedir=__clabNodeDir__",
	)

	want := fmt.Sprintf(
		"lab=clab-topo14,dir=%s,node=__clabNodeName__,nodedir=__clabNodeDir__",
		c.TopoPaths.TopologyLabDir(),
	)

	if got != want {
		t.Fatalf("unexpected magic var replacement, want %q got %q", want, got)
	}
}

// A key algorithm containerlab cannot generate must fail the node config build
// with a clear message, before certificate generation starts.
func TestCreateNodeCfgCertificateKeyAlgorithm(t *testing.T) {
	topoFile := filepath.Join(t.TempDir(), "test.clab.yml")
	if err := os.WriteFile(topoFile, []byte("name: test\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	topoPaths, err := clabtypes.NewTopoPaths(topoFile, nil)
	if err != nil {
		t.Fatal(err)
	}

	if err := topoPaths.SetLabDir(t.TempDir()); err != nil {
		t.Fatal(err)
	}

	issue := true

	tests := []struct {
		name        string
		alg         string
		wantAlg     string
		wantErrPart string
	}{
		{name: "unset stays unset", wantAlg: ""},
		{name: "rsa", alg: "rsa", wantAlg: "rsa"},
		{name: "ecdsa", alg: "ecdsa", wantAlg: "ecdsa"},
		{
			name:        "unknown algorithm",
			alg:         "dsa",
			wantErrPart: `invalid certificate key-algorithm "dsa"`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			topology := clabtypes.NewTopology()
			topology.Nodes["node1"] = &clabtypes.NodeDefinition{
				Kind: "test",
				Certificate: &clabtypes.CertificateConfig{
					Issue:        &issue,
					KeyAlgorithm: tt.alg,
				},
			}

			prefix := "clab"
			c := &CLab{
				Config: &Config{
					Name:     "test",
					Prefix:   &prefix,
					Mgmt:     &clabtypes.MgmtNet{},
					Topology: topology,
				},
				Reg:       clabnodes.NewNodeRegistry(),
				TopoPaths: topoPaths,
			}

			cfg, err := c.createNodeCfg("node1", topology.Nodes["node1"], 0)
			if tt.wantErrPart != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErrPart) {
					t.Fatalf("error = %v, want it to contain %q", err, tt.wantErrPart)
				}

				return
			}

			if err != nil {
				t.Fatal(err)
			}

			if got := cfg.Certificate.KeyAlgorithm; got != tt.wantAlg {
				t.Fatalf("Certificate.KeyAlgorithm = %q, want %q", got, tt.wantAlg)
			}
		})
	}
}

// The key size is checked together with the algorithm, because a size inherited
// for one algorithm may be invalid for another.
func TestCreateNodeCfgCertificateAlgorithmAndSize(t *testing.T) {
	topoFile := filepath.Join(t.TempDir(), "test.clab.yml")
	if err := os.WriteFile(topoFile, []byte("name: test\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	topoPaths, err := clabtypes.NewTopoPaths(topoFile, nil)
	if err != nil {
		t.Fatal(err)
	}

	if err := topoPaths.SetLabDir(t.TempDir()); err != nil {
		t.Fatal(err)
	}

	issue := true
	defaultKeySize := 4096

	tests := []struct {
		name        string
		alg         string
		size        int
		wantErrPart string
	}{
		{name: "inherited rsa size with rsa", alg: "rsa"},
		{name: "explicit ecdsa size", alg: "ecdsa", size: 384},
		{
			name:        "inherited rsa size with ecdsa",
			alg:         "ecdsa",
			wantErrPart: "invalid certificate key-size 4096",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			topology := clabtypes.NewTopology()
			topology.Defaults = &clabtypes.NodeDefinition{
				Certificate: &clabtypes.CertificateConfig{
					Issue:   &issue,
					KeySize: defaultKeySize,
				},
			}

			cert := &clabtypes.CertificateConfig{
				Issue:        &issue,
				KeyAlgorithm: tt.alg,
				KeySize:      tt.size,
			}

			topology.Nodes["node1"] = &clabtypes.NodeDefinition{
				Kind:        "test",
				Certificate: cert,
			}

			prefix := "clab"
			c := &CLab{
				Config: &Config{
					Name:     "test",
					Prefix:   &prefix,
					Mgmt:     &clabtypes.MgmtNet{},
					Topology: topology,
				},
				Reg:       clabnodes.NewNodeRegistry(),
				TopoPaths: topoPaths,
			}

			_, err := c.createNodeCfg("node1", topology.Nodes["node1"], 0)
			if tt.wantErrPart != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErrPart) {
					t.Fatalf("error = %v, want it to contain %q", err, tt.wantErrPart)
				}

				return
			}

			if err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestCertificateAuthoritySetupRejectsInvalidAlgorithmAndSize(t *testing.T) {
	for _, tc := range []struct {
		name     string
		alg      string
		size     int
		wantPart string
	}{
		{name: "dsa", alg: "dsa", wantPart: `invalid certificate-authority key-algorithm "dsa"`},
		{
			name: "bad ecdsa size", alg: "ecdsa", size: 2048,
			wantPart: "invalid certificate-authority key-size",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tempDir := t.TempDir()
			topoFile := filepath.Join(tempDir, "topology.clab.yml")
			if err := os.WriteFile(topoFile, []byte("name: ca\n"), 0o600); err != nil {
				t.Fatal(err)
			}

			c, err := NewContainerLab()
			if err != nil {
				t.Fatal(err)
			}

			if err := c.TopoPaths.SetTopologyFilePath(topoFile); err != nil {
				t.Fatal(err)
			}

			c.Config.Name = "ca"
			c.Config.Settings = &clabtypes.Settings{
				CertificateAuthority: &clabtypes.CertificateAuthority{
					KeyAlgorithm: tc.alg,
					KeySize:      tc.size,
				},
			}

			if err := c.TopoPaths.SetLabDirByPrefix(c.Config.Name); err != nil {
				t.Fatal(err)
			}

			err = c.certificateAuthoritySetup()
			if err == nil || !strings.Contains(err.Error(), tc.wantPart) {
				t.Fatalf("error = %v, want it to contain %q", err, tc.wantPart)
			}
		})
	}
}
