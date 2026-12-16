// Copyright 2020 Nokia
// Licensed under the BSD 3-Clause License.
// SPDX-License-Identifier: BSD-3-Clause

package core

import (
	"slices"
	"strings"
	"testing"
	"text/template"

	clabmocksmocknodes "github.com/srl-labs/containerlab/mocks/mocknodes"
	clabtypes "github.com/srl-labs/containerlab/types"
	"go.uber.org/mock/gomock"
)

// renderSSHConfig renders the embedded ssh_config template for the given nodes and
// returns the produced config text. It mirrors the rendering done in addSSHConfig.
func renderSSHConfig(t *testing.T, nodes []SSHConfigNodeTmpl) string {
	t.Helper()

	tmpl, err := template.New("sshconfig").Parse(sshConfigTemplate)
	if err != nil {
		t.Fatalf("failed to parse ssh config template: %v", err)
	}

	var sb strings.Builder
	if err := tmpl.Execute(&sb, &SSHConfigTmpl{
		TopologyName: "test",
		Nodes:        nodes,
	}); err != nil {
		t.Fatalf("failed to execute ssh config template: %v", err)
	}

	return sb.String()
}

func TestSSHConfigNodeNames(t *testing.T) {
	tests := []struct {
		name          string
		cfg           *clabtypes.NodeConfig
		containerName string
		want          []string
	}{
		{
			name: "container name matching long name is not duplicated",
			cfg: &clabtypes.NodeConfig{
				LongName:    "clab-test-node",
				ContainerID: "20a28c8c1aa2d9dc",
			},
			containerName: "clab-test-node",
			want:          []string{"clab-test-node", "20a28c8c1aa2"},
		},
		{
			name: "different container name is included",
			cfg: &clabtypes.NodeConfig{
				LongName:    "clab-test-sr2se",
				ContainerID: "20a28c8c1aa2d9dc",
			},
			containerName: "clab-test-sr2se-a",
			want:          []string{"clab-test-sr2se", "clab-test-sr2se-a", "20a28c8c1aa2"},
		},
		{
			name: "short container ID is omitted",
			cfg: &clabtypes.NodeConfig{
				LongName:    "clab-test-node",
				ContainerID: "short",
			},
			containerName: "clab-test-node",
			want:          []string{"clab-test-node"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			n := clabmocksmocknodes.NewMockNode(ctrl)
			n.EXPECT().Config().Return(tt.cfg)
			n.EXPECT().GetContainerName().Return(tt.containerName)

			if got := sshConfigNodeNames(n); !slices.Equal(got, tt.want) {
				t.Fatalf("sshConfigNodeNames() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestSSHConfigIdentityFileRendering(t *testing.T) {
	tests := []struct {
		name          string
		node          SSHConfigNodeTmpl
		wantContains  []string
		wantNotContns []string
	}{
		{
			name: "identity file rendered when set",
			node: SSHConfigNodeTmpl{
				Names:        []string{"clab-test-node"},
				Username:     "admin",
				IdentityFile: "/home/user/.ssh/id_node",
				SSHConfig:    &clabtypes.SSHConfig{},
			},
			wantContains: []string{
				"User admin",
				`IdentityFile "/home/user/.ssh/id_node"`,
			},
		},
		{
			name: "no identity file line when unset",
			node: SSHConfigNodeTmpl{
				Names:     []string{"clab-test-node"},
				Username:  "admin",
				SSHConfig: &clabtypes.SSHConfig{},
			},
			wantContains: []string{"User admin"},
			wantNotContns: []string{
				"IdentityFile",
			},
		},
		{
			name: "identity file rendered without username",
			node: SSHConfigNodeTmpl{
				Names:        []string{"clab-test-node"},
				IdentityFile: "~/.ssh/id_node",
				SSHConfig:    &clabtypes.SSHConfig{},
			},
			wantContains: []string{`IdentityFile "~/.ssh/id_node"`},
			wantNotContns: []string{
				"User ",
			},
		},
		{
			name: "identity file with spaces is quoted",
			node: SSHConfigNodeTmpl{
				Names:        []string{"clab-test-node"},
				IdentityFile: "/home/user/my keys/id_node",
				SSHConfig:    &clabtypes.SSHConfig{},
			},
			wantContains: []string{`IdentityFile "/home/user/my keys/id_node"`},
		},
		{
			name: "extra hostnames rendered on Host line",
			node: SSHConfigNodeTmpl{
				Names:     []string{"clab-test-sr2se", "clab-test-sr2se-a", "20a28c8c1aa2"},
				Username:  "admin",
				SSHConfig: &clabtypes.SSHConfig{},
			},
			wantContains: []string{
				"Host clab-test-sr2se clab-test-sr2se-a 20a28c8c1aa2",
				"User admin",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := renderSSHConfig(t, []SSHConfigNodeTmpl{tt.node})

			for _, want := range tt.wantContains {
				if !strings.Contains(got, want) {
					t.Errorf("rendered config missing %q\n--- config ---\n%s", want, got)
				}
			}
			for _, notWant := range tt.wantNotContns {
				if strings.Contains(got, notWant) {
					t.Errorf(
						"rendered config unexpectedly contains %q\n--- config ---\n%s",
						notWant,
						got,
					)
				}
			}
		})
	}
}
