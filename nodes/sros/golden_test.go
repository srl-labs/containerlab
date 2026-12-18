// Copyright 2026 Nokia
// Licensed under the BSD 3-Clause License.
// SPDX-License-Identifier: BSD-3-Clause

package sros

import (
	"context"
	"flag"
	"os"
	"path/filepath"
	"testing"

	clabmocksmockruntime "github.com/srl-labs/containerlab/mocks/mockruntime"
	clabtypes "github.com/srl-labs/containerlab/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
)

var update = flag.Bool("update", false, "rewrite the golden files under test_data/golden")

// TestDefaultConfigGolden pins the generated SR-SIM default config per node family, config mode
// and template version.
func TestDefaultConfigGolden(t *testing.T) {
	tests := []struct {
		name     string
		nodeType string
		mode     ConfigMode
		version  string
	}{
		{name: "sr-1-md-latest", nodeType: "sr-1", mode: ConfigModeModelDriven, version: "0.0.0"},
		{name: "sr-1-md-25.7", nodeType: "sr-1", mode: ConfigModeModelDriven, version: "25.7.R1"},
		{name: "sr-1-classic", nodeType: "sr-1", mode: ConfigModeClassic, version: "0.0.0"},
		{name: "sr-1-mixed", nodeType: "sr-1", mode: ConfigModeMixed, version: "0.0.0"},
		{name: "ixr-r6-md", nodeType: "ixr-r6", mode: ConfigModeModelDriven, version: "0.0.0"},
		{name: "sar-hm-md", nodeType: "sar-hm", mode: ConfigModeModelDriven, version: "0.0.0"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			mockRt := clabmocksmockruntime.NewMockContainerRuntime(ctrl)
			mockRt.EXPECT().Mgmt().Return(&clabtypes.MgmtNet{MTU: 1500}).AnyTimes()

			issueCert := false
			n := newSrosComponentConfigTestNode(tt.nodeType, nil, nil)
			n.Cfg.Certificate = &clabtypes.CertificateConfig{Issue: &issueCert}
			n.Cfg.Credentials = clabtypes.NodeCredentials{
				Username: defaultCredentials.GetUsername(),
				Password: defaultCredentials.GetPassword(),
			}
			kindSpecificConfig.Of(n.Cfg).ConfigMode = tt.mode
			n.WithRuntime(mockRt)
			n.swVersion = n.parseVersionString(tt.version)

			got, err := n.buildStartupConfig(context.Background(), false)
			require.NoError(t, err)

			golden := filepath.Join("test_data", "golden", tt.name+".cfg")
			if *update {
				require.NoError(t, os.MkdirAll(filepath.Dir(golden), 0o755))
				require.NoError(t, os.WriteFile(golden, []byte(got), 0o644))
			}

			want, err := os.ReadFile(golden)
			require.NoError(t, err, "run with -update to create the golden file")
			assert.Equal(t, string(want), got)
		})
	}
}
