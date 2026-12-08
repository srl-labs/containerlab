package sros

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	clabconstants "github.com/srl-labs/containerlab/constants"
	clabexec "github.com/srl-labs/containerlab/exec"
	clabmocksmocknodes "github.com/srl-labs/containerlab/mocks/mocknodes"
	clabmocksmockruntime "github.com/srl-labs/containerlab/mocks/mockruntime"
	clabnodes "github.com/srl-labs/containerlab/nodes"
	clabruntime "github.com/srl-labs/containerlab/runtime"
	clabtypes "github.com/srl-labs/containerlab/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
)

func TestSrosLinkApplyMode(t *testing.T) {
	if got := (&sros{}).LinkApplyMode(context.Background()); got != clabnodes.LinkApplyModeLive {
		t.Fatalf("LinkApplyMode() = %q, want %q", got, clabnodes.LinkApplyModeLive)
	}
}

func TestSrsimPlatform(t *testing.T) {
	assert.Same(t, srsimPlatform, (&sros{}).plat())
	assert.Equal(t, &srosPlatform{
		kind:            "nokia_srsim",
		productName:     "SR-SIM",
		imageTitle:      "srsim",
		readyTimeout:    time.Minute,
		readyProbes:     srsimReadyProbes,
		interfaceHelp:   InterfaceHelp,
		linkApplyMode:   clabnodes.LinkApplyModeLive,
		fallbackVersion: "25.7.R1",
		requireSlot:     true,
		mountLicense:    true,
		chassisInfo:     true,
	}, srsimPlatform)
}

func TestReadyFailsFastOnExitedContainer(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockRt := clabmocksmockruntime.NewMockContainerRuntime(ctrl)
	mockRt.EXPECT().GetContainerStatus(gomock.Any(), gomock.Any()).Return(clabruntime.Stopped)

	n := newSrosComponentConfigTestNode("sr-1", nil, nil)
	n.WithRuntime(mockRt)

	start := time.Now()
	err := n.Ready(context.Background())
	require.ErrorContains(t, err, "exited while waiting for it to boot")
	assert.Less(t, time.Since(start), time.Second)

	t.Run("transient inspect error keeps polling", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		mockRt := clabmocksmockruntime.NewMockContainerRuntime(ctrl)
		gomock.InOrder(
			mockRt.EXPECT().GetContainerStatus(gomock.Any(), gomock.Any()).
				Return(clabruntime.NotFound),
			mockRt.EXPECT().GetContainerStatus(gomock.Any(), gomock.Any()).
				Return(clabruntime.Running).AnyTimes(),
		)
		mockRt.EXPECT().Exec(gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(func(_ context.Context, _ string, cmd *clabexec.ExecCmd) (*clabexec.ExecResult, error) {
				return clabexec.NewExecResult(cmd), nil
			})

		n := newSrosComponentConfigTestNode("sr-1", nil, nil)
		n.WithRuntime(mockRt)

		require.NoError(t, n.Ready(context.Background()))
	})

	t.Run("Running", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		mockRt := clabmocksmockruntime.NewMockContainerRuntime(ctrl)
		mockRt.EXPECT().GetContainerStatus(gomock.Any(), gomock.Any()).Return(clabruntime.Running)
		mockRt.EXPECT().Exec(gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(func(_ context.Context, _ string, cmd *clabexec.ExecCmd) (*clabexec.ExecResult, error) {
				return clabexec.NewExecResult(cmd), nil
			})

		n := newSrosComponentConfigTestNode("sr-1", nil, nil)
		n.WithRuntime(mockRt)

		require.NoError(t, n.Ready(context.Background()))
	})
}

func TestCheckPortWithRetry(t *testing.T) {
	seed, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)

	addr := seed.Addr().(*net.TCPAddr)
	port := addr.Port
	require.NoError(t, seed.Close())

	done := make(chan struct{})
	errCh := make(chan error, 1)
	go func() {
		defer close(done)

		time.Sleep(50 * time.Millisecond)
		ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
		if err != nil {
			errCh <- err
			return
		}
		defer ln.Close()

		conn, err := ln.Accept()
		if err != nil {
			errCh <- err
			return
		}
		conn.Close()
	}()

	ok, err := CheckPortWithRetry("127.0.0.1", port, time.Second, 10, 25*time.Millisecond)
	require.NoError(t, err)
	require.True(t, ok)

	select {
	case <-done:
		select {
		case err := <-errCh:
			require.NoError(t, err)
		default:
		}
	case <-time.After(time.Second):
		t.Fatal("listener did not accept a connection")
	}
}

func Test_sros_verifyImage(t *testing.T) {
	ctx := context.Background()

	t.Run("nil_runtime_returns_nil", func(t *testing.T) {
		n := &sros{}
		n.DefaultNode = *clabnodes.NewDefaultNode(n)
		n.Cfg = &clabtypes.NodeConfig{ShortName: "n1", Image: "img"}
		err := n.verifyImage(ctx)
		assert.NoError(t, err)
	})

	t.Run("inspect_not_implemented_returns_nil", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		mockRt := clabmocksmockruntime.NewMockContainerRuntime(ctrl)
		mockRt.EXPECT().
			InspectImage(gomock.Any(), "img").
			Return(nil, fmt.Errorf("InspectImage not implemented for Podman runtime"))
		n := &sros{}
		n.DefaultNode = *clabnodes.NewDefaultNode(n)
		n.Cfg = &clabtypes.NodeConfig{ShortName: "n1", Image: "img"}
		n.WithRuntime(mockRt)
		err := n.verifyImage(ctx)
		assert.NoError(t, err)
	})

	t.Run("image_with_vrnetlab_label_returns_error", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		mockRt := clabmocksmockruntime.NewMockContainerRuntime(ctrl)
		mockRt.EXPECT().
			InspectImage(gomock.Any(), "img").
			Return(&clabruntime.ImageInspect{
				Config: clabruntime.ImageConfig{
					Labels: map[string]string{vrnetlabVersionLabel: "abc"},
				},
			}, nil)
		n := &sros{}
		n.DefaultNode = *clabnodes.NewDefaultNode(n)
		n.Cfg = &clabtypes.NodeConfig{ShortName: "n1", Image: "img"}
		n.WithRuntime(mockRt)
		err := n.verifyImage(ctx)
		require.EqualError(
			t,
			err,
			`node "n1": kind is nokia_srsim but the image is a vrnetlab image; use kind: nokia_sros with this image, or use the SR-SIM container image for kind: nokia_srsim`,
		)
	})

	t.Run("image_with_srsim_title_returns_nil", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		mockRt := clabmocksmockruntime.NewMockContainerRuntime(ctrl)
		mockRt.EXPECT().
			InspectImage(gomock.Any(), "img").
			Return(&clabruntime.ImageInspect{
				Config: clabruntime.ImageConfig{
					Labels: map[string]string{srosImageTitleLabel: srosImageTitle},
				},
			}, nil)
		n := &sros{}
		n.DefaultNode = *clabnodes.NewDefaultNode(n)
		n.Cfg = &clabtypes.NodeConfig{ShortName: "n1", Image: "img"}
		n.WithRuntime(mockRt)
		err := n.verifyImage(ctx)
		assert.NoError(t, err)
	})

	t.Run("image_without_correct_labels_returns_nil_and_warns", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		mockRt := clabmocksmockruntime.NewMockContainerRuntime(ctrl)
		mockRt.EXPECT().
			InspectImage(gomock.Any(), "img").
			Return(&clabruntime.ImageInspect{
				Config: clabruntime.ImageConfig{
					Labels: map[string]string{"other": "label"},
				},
			}, nil)
		n := &sros{}
		n.DefaultNode = *clabnodes.NewDefaultNode(n)
		n.Cfg = &clabtypes.NodeConfig{ShortName: "n1", Image: "img"}
		n.WithRuntime(mockRt)
		err := n.verifyImage(ctx)
		assert.NoError(t, err)
	})
}

func Test_sros_buildStartupConfig(t *testing.T) {
	t.Run("full_config_from_file", func(t *testing.T) {
		dir := t.TempDir()
		cfgPath := filepath.Join(dir, "startup.cfg")
		const content = "system name foo\n"
		require.NoError(t, os.WriteFile(cfgPath, []byte(content), 0o600))

		n := &sros{}
		n.DefaultNode = *clabnodes.NewDefaultNode(n)
		n.Cfg = &clabtypes.NodeConfig{
			ShortName:     "n1",
			LongName:      "lab-n1",
			StartupConfig: cfgPath,
		}
		n.swVersion = &SrosVersion{"0", "0", "0"}

		cfg, err := n.buildStartupConfig(context.Background(), false) // full config, not partial
		require.NoError(t, err)
		assert.Contains(t, cfg, "system name foo")
	})

	t.Run("default_and_partial_path", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		mockRt := clabmocksmockruntime.NewMockContainerRuntime(ctrl)
		mockRt.EXPECT().Mgmt().Return(&clabtypes.MgmtNet{MTU: 1500}).AnyTimes()

		issueCert := false
		n := &sros{}
		n.DefaultNode = *clabnodes.NewDefaultNode(n)
		n.Cfg = &clabtypes.NodeConfig{
			ShortName:     "n1",
			LongName:      "lab-n1",
			NodeType:      "sr-1",
			StartupConfig: "",
			Certificate:   &clabtypes.CertificateConfig{Issue: &issueCert},
			TLSKey:        "",
			TLSCert:       "",
			TLSAnchor:     "",
			LabDir:        t.TempDir(),
		}
		kindSpecificConfig.Of(n.Cfg).ConfigMode = ConfigModeModelDriven
		n.WithRuntime(mockRt)
		n.swVersion = &SrosVersion{"0", "0", "0"}

		cfg, err := n.buildStartupConfig(
			context.Background(),
			true,
		) // no full config; use default + partial
		require.NoError(t, err)
		assert.NotEmpty(t, cfg)
		// Default config should include typical SR OS snippets (banner, system, etc.)
		assert.Contains(t, cfg, "Welcome to Nokia SR OS")
	})
}

func Test_sros_generateComponentConfig(t *testing.T) {
	integratedDefaults := []struct {
		name      string
		nodeType  string
		cardType  string
		mdas      MDAS
		powerType string
	}{
		{
			name:     "integrated_sr1_default",
			nodeType: "sr-1",
			cardType: "iom-1",
			mdas: MDAS{
				{Slot: 1, Type: "me6-100gb-qsfp28"},
				{Slot: 2, Type: "me12-100gb-qsfp28"},
			},
		},
		{
			name:      "integrated_sr1s_default",
			nodeType:  "sr-1s",
			cardType:  "xcm-1s",
			mdas:      MDAS{{Slot: 1, Type: "s36-100gb-qsfp28"}},
			powerType: "ps-a4-shelf-dc",
		},
		{
			name:     "integrated_ixr_r6_default",
			nodeType: "ixr-r6",
			cardType: "iom-ixr-r6",
			mdas:     MDAS{{Slot: 1, Type: "m6-10g-sfp++1-100g-qsfp28"}},
		},
		{
			name:     "integrated_ixr_e2_default",
			nodeType: "ixr-e2",
			cardType: "imm2-qsfpdd+2-qsfp28+24-sfp28",
			mdas:     MDAS{{Slot: 1, Type: "m2-qsfpdd+2-qsfp28+24-sfp28"}},
		},
		{
			name:     "integrated_ixr_e2c_default",
			nodeType: "ixr-e2c",
			cardType: "imm12-sfp28+2-qsfp28",
			mdas:     MDAS{{Slot: 1, Type: "m12-sfp28+2-qsfp28"}},
		},
		{
			name:     "integrated_ixr_e2n_default",
			nodeType: "ixr-e2n",
			cardType: "imm4-sfp+4-sfp+",
			mdas:     MDAS{{Slot: 1, Type: "m4-sfp+4-sfp+"}},
		},
		{
			name:     "integrated_ixr_e2n_s_default",
			nodeType: "ixr-e2n-s",
			cardType: "imm4-sfp+4-sfp+-s",
			mdas:     MDAS{{Slot: 1, Type: "m4-sfp+4-sfp+-s"}},
		},
		{
			name:     "integrated_ixr_e3c_default",
			nodeType: "ixr-e3c",
			cardType: "imm4-qsfp28+16-sfp28+8-sfp56",
			mdas:     MDAS{{Slot: 1, Type: "m4-qsfp28+16-sfp28+8-sfp56"}},
		},
		{
			name:     "integrated_ixr_e3x_default",
			nodeType: "ixr-e3x",
			cardType: "imm16-sfp112+15-sfp56+6-qsfpdd",
			mdas:     MDAS{{Slot: 1, Type: "m16-sfp112+15-sfp56+6-qsfpdd"}},
		},
		{
			name:     "integrated_ixr_e2sc_default",
			nodeType: "ixr-e2sc",
			cardType: "imm16-sfp++4-sfp28",
			mdas:     MDAS{{Slot: 1, Type: "m16-sfp++4-sfp28"}},
		},
		{
			name:     "integrated_ixr_ec_default",
			nodeType: "ixr-ec",
			cardType: "imm4-1g-tx+20-1g-sfp+6-10g-sfp+",
			mdas:     MDAS{{Slot: 1, Type: "m4-1g-tx+20-1g-sfp+6-10g-sfp+"}},
		},
	}
	for _, tc := range integratedDefaults {
		t.Run(tc.name, func(t *testing.T) {
			n := newSrosComponentConfigTestNode(tc.nodeType, nil, nil)

			cfg := n.generateComponentConfig(context.Background())

			assert.Contains(
				t,
				cfg,
				fmt.Sprintf("/configure card 1 card-type %s admin-state enable", tc.cardType),
			)
			for _, mda := range tc.mdas {
				assert.Contains(t, cfg, fmt.Sprintf(
					"/configure card 1 mda %d mda-type %s admin-state enable",
					mda.Slot,
					mda.Type,
				))
			}
			if tc.powerType == "" {
				assert.NotContains(t, cfg, "power-shelf")
				assert.NotContains(t, cfg, "power-module")
			} else {
				assert.Contains(
					t,
					cfg,
					fmt.Sprintf("power-shelf 1 power-shelf-type %s", tc.powerType),
				)
				assert.Equal(t, 4, strings.Count(cfg, "power-module-type ps-a-dc-6000"))
			}
		})
	}

	t.Run("integrated_component_mda_override_preserves_default_mda_slots", func(t *testing.T) {
		n := newSrosComponentConfigTestNode("sr-1", nil, []*Component{
			{MDA: MDAS{{Slot: 1, Type: "custom-mda"}}},
		})

		cfg := n.generateComponentConfig(context.Background())

		assert.Contains(t, cfg, "/configure card 1 card-type iom-1 admin-state enable")
		assert.Contains(t, cfg, "/configure card 1 mda 1 mda-type custom-mda admin-state enable")
		assert.Contains(
			t,
			cfg,
			"/configure card 1 mda 2 mda-type me12-100gb-qsfp28 admin-state enable",
		)
	})

	t.Run("integrated_xiom_replaces_default_mdas", func(t *testing.T) {
		n := newSrosComponentConfigTestNode("sr-1s", nil, []*Component{
			{
				XIOM: XIOMS{
					{
						Slot: 1,
						Type: "iom-s-3.0t",
						MDA: MDAS{
							{Slot: 1, Type: "ms18-100gb-qsfp28"},
							{Slot: 2, Type: "ms2-400gb-qsfpdd+2-100gb-qsfp28"},
						},
					},
				},
			},
		})

		cfg := n.generateComponentConfig(context.Background())

		assert.Contains(t, cfg, "/configure card 1 card-type xcm-1s admin-state enable")
		assert.Contains(t, cfg, "/configure card 1 xiom x1 xiom-type iom-s-3.0t admin-state enable")
		assert.Contains(
			t,
			cfg,
			"/configure card 1 xiom x1 mda 1 mda-type ms18-100gb-qsfp28 admin-state enable",
		)
		assert.Contains(
			t,
			cfg,
			"/configure card 1 xiom x1 mda 2 mda-type ms2-400gb-qsfpdd+2-100gb-qsfp28 admin-state enable",
		)
		assert.NotContains(t, cfg, "s36-100gb-qsfp28")
	})

	t.Run("integrated_env_mda_overrides_default_component_config", func(t *testing.T) {
		n := newSrosComponentConfigTestNode(
			"sr-1",
			map[string]string{envNokiaSrosMDA + "_1": "env-mda"},
			nil,
		)

		cfg := n.generateComponentConfig(context.Background())

		assert.Contains(
			t,
			cfg,
			"/configure card 1 mda 1 mda-type env-mda admin-state enable",
		)
		assert.Contains(
			t,
			cfg,
			"/configure card 1 mda 2 mda-type me12-100gb-qsfp28 admin-state enable",
		)
		assert.NotContains(t, cfg, "me6-100gb-qsfp28")
	})

	t.Run("integrated_env_mda_overrides_component_mda", func(t *testing.T) {
		n := newSrosComponentConfigTestNode(
			"sr-1",
			map[string]string{envNokiaSrosMDA + "_1": "from-env"},
			[]*Component{{MDA: MDAS{{Slot: 1, Type: "from-component"}}}},
		)

		cfg := n.generateComponentConfig(context.Background())

		assert.Contains(
			t,
			cfg,
			"/configure card 1 mda 1 mda-type from-env admin-state enable",
		)
		assert.NotContains(t, cfg, "from-component")
	})

	t.Run("integrated_card_override_skips_component_config", func(t *testing.T) {
		n := newSrosComponentConfigTestNode(
			"sr-1s",
			map[string]string{
				envNokiaSrosCard:       "cpm-1s",
				envNokiaSrosMDA + "_1": "env-mda",
			},
			nil,
		)

		assert.Empty(t, n.generateComponentConfig(context.Background()))
	})

	t.Run("integrated_component_override_adds_mda_slot", func(t *testing.T) {
		n := newSrosComponentConfigTestNode("ixr-r6", nil, []*Component{
			{MDA: MDAS{{Slot: 3, Type: "m20-1g-csfp"}}},
		})

		cfg := n.generateComponentConfig(context.Background())

		assert.Contains(
			t,
			cfg,
			"/configure card 1 mda 1 mda-type m6-10g-sfp++1-100g-qsfp28 admin-state enable",
		)
		assert.Contains(t, cfg, "/configure card 1 mda 3 mda-type m20-1g-csfp admin-state enable")
	})

	t.Run("disabled_component_config_returns_empty", func(t *testing.T) {
		n := newSrosComponentConfigTestNode("sr-1", nil, nil)
		kindSpecificConfig.Of(n.Cfg).GenComponentConfig = false

		assert.Empty(t, n.generateComponentConfig(context.Background()))
	})

	t.Run("classic_config_returns_empty", func(t *testing.T) {
		n := newSrosComponentConfigTestNode("sr-1", nil, nil)
		kindSpecificConfig.Of(n.Cfg).ConfigMode = ConfigModeClassic

		assert.Empty(t, n.generateComponentConfig(context.Background()))
	})

	t.Run("distributed_components_still_generate", func(t *testing.T) {
		n := newSrosComponentConfigTestNode("sr-2s", nil, nil)
		kindSpecificConfig.Of(n.Cfg).SFM = "sfm-2s"
		n.rootCtrName = "clab-test-sr2s-a"
		n.rootComponents = []*Component{
			{Slot: slotAName, Type: "cpm-2s"},
			{
				Slot: "1",
				Type: "xcm-2s",
				XIOM: XIOMS{
					{
						Slot: 1,
						Type: "iom-s-3.0t",
						MDA:  MDAS{{Slot: 1, Type: "ms18-100gb-qsfp28"}},
					},
				},
			},
		}

		cfg := n.generateComponentConfig(context.Background())

		assert.Contains(t, cfg, "/configure card 1 card-type xcm-2s admin-state enable")
		assert.Contains(t, cfg, "/configure sfm 1 sfm-type sfm-2s admin-state enable")
		assert.Contains(t, cfg, "/configure card 1 xiom x1 xiom-type iom-s-3.0t admin-state enable")
		assert.Contains(
			t,
			cfg,
			"/configure card 1 xiom x1 mda 1 mda-type ms18-100gb-qsfp28 admin-state enable",
		)
		assert.Contains(t, cfg, "power-shelf 1 power-shelf-type ps-a4-shelf-dc")
	})
}

func Test_sros_integratedComponentOverrides(t *testing.T) {
	t.Run("integrated_component_override_sets_env", func(t *testing.T) {
		n := newSrosInitTestNode("ixr-r6", []*Component{
			{
				Slot: slotBName,
				Type: "cpiom-ixr-r6",
				MDA:  MDAS{{Slot: 3, Type: "m20-1g-csfp"}},
			},
		})

		err := n.Init(n.Cfg)

		require.NoError(t, err)
		assert.True(t, n.isStandaloneNode())
		assert.Equal(t, slotBName, n.Cfg.Env[envNokiaSrosSlot])
		assert.Equal(t, "cpiom-ixr-r6", n.Cfg.Env[envNokiaSrosCard])
		assert.Equal(t, "m20-1g-csfp", n.Cfg.Env[envNokiaSrosMDA+"_3"])

		assert.Empty(t, n.generateComponentConfig(context.Background()))
	})

	t.Run("integrated_component_xiom_sets_env", func(t *testing.T) {
		n := newSrosInitTestNode("sr-1s", []*Component{
			{
				XIOM: XIOMS{
					{
						Slot: 1,
						Type: "iom-s-3.0t",
						MDA:  MDAS{{Slot: 1, Type: "ms18-100gb-qsfp28"}},
					},
				},
			},
		})

		require.NoError(t, n.Init(n.Cfg))
		assert.Equal(t, "iom-s-3.0t", n.Cfg.Env[envNokiaSrosXIOM+"_X1"])
		assert.Equal(t, "ms18-100gb-qsfp28", n.Cfg.Env[envNokiaSrosMDA+"_X1_1"])

		cfg := n.generateComponentConfig(context.Background())
		assert.Contains(t, cfg, "/configure card 1 xiom x1 xiom-type iom-s-3.0t admin-state enable")
		assert.Contains(
			t,
			cfg,
			"/configure card 1 xiom x1 mda 1 mda-type ms18-100gb-qsfp28 admin-state enable",
		)
	})

	t.Run("integrated_rejects_multiple_components", func(t *testing.T) {
		for _, tc := range []struct {
			nodeType   string
			components []*Component
		}{
			{"sr-1", []*Component{{Slot: slotAName}, {Slot: slotBName}}},
			{"ixr-r6", []*Component{{Slot: slotAName}, {Slot: "1"}}},
			{"ixr-r6", []*Component{{Slot: slotAName}, {}}},
		} {
			n := newSrosInitTestNode(tc.nodeType, tc.components)

			err := n.Init(n.Cfg)

			require.Error(t, err, tc.nodeType)
			assert.Contains(t, err.Error(), "at most one component override")
		}
	})

	t.Run("redundant_integrated_components_are_distributed", func(t *testing.T) {
		n := newSrosInitTestNode("ixr-r6", []*Component{
			{Slot: slotAName, MDA: MDAS{{Slot: 3, Type: "m20-1g-csfp"}}},
			{Slot: slotBName},
		})

		require.NoError(t, n.Init(n.Cfg))
		assert.True(t, n.isDistributedBaseNode())
		require.Len(t, n.componentNodes, 2)

		cpmA := n.componentNodes[0].(*sros)
		cpmB := n.componentNodes[1].(*sros)
		assert.Equal(t, slotAName, cpmA.Config().Env[envNokiaSrosSlot])
		assert.Equal(t, slotBName, cpmB.Config().Env[envNokiaSrosSlot])
		assert.Equal(t, "container:n1-netns", cpmA.Config().NetworkMode)
		assert.Equal(t, "container:n1-netns", cpmB.Config().NetworkMode)

		cfgA := cpmA.generateComponentConfig(context.Background())
		assert.Contains(t, cfgA, "/configure card 1 card-type iom-ixr-r6 admin-state enable")
		assert.Contains(
			t,
			cfgA,
			"/configure card 1 mda 1 mda-type m6-10g-sfp++1-100g-qsfp28 admin-state enable",
		)
		assert.Contains(t, cfgA, "/configure card 1 mda 3 mda-type m20-1g-csfp admin-state enable")

		cfgB := cpmB.generateComponentConfig(context.Background())
		assert.Contains(t, cfgB, "/configure card 1 card-type iom-ixr-r6 admin-state enable")
		assert.NotContains(t, cfgB, "m20-1g-csfp")
	})

	t.Run("lowercase_integrated_slots_resolve_to_cpm_a", func(t *testing.T) {
		n := newSrosInitTestNode("ixr-r6", []*Component{
			{Slot: "a"},
			{Slot: "b"},
		})

		require.NoError(t, n.Init(n.Cfg))
		slot, err := n.cpmSlot()
		require.NoError(t, err)
		assert.Equal(t, slotAName, slot)
	})

	t.Run("node_env_overrides_component_mda", func(t *testing.T) {
		n := newSrosInitTestNode("sr-1", []*Component{
			{MDA: MDAS{{Slot: 1, Type: "from-component"}}},
		})
		n.Cfg.Env = map[string]string{envNokiaSrosMDA + "_1": "from-env"}

		require.NoError(t, n.Init(n.Cfg))
		assert.Equal(t, "from-env", n.Cfg.Env[envNokiaSrosMDA+"_1"])

		cfg := n.generateComponentConfig(context.Background())
		assert.Contains(t, cfg, "/configure card 1 mda 1 mda-type from-env admin-state enable")
		assert.NotContains(t, cfg, "from-component")
	})

	t.Run("node_env_overrides_sfm", func(t *testing.T) {
		n := newSrosInitTestNode("sr-1", nil)
		kindSpecificConfig.Of(n.Cfg).SFM = "from-sfm"
		n.Cfg.Env = map[string]string{envNokiaSrosSFM: "from-env"}

		require.NoError(t, n.Init(n.Cfg))
		assert.Equal(t, "from-env", n.Cfg.Env[envNokiaSrosSFM])
	})

	t.Run("distributed_node_env_overrides_component_mda", func(t *testing.T) {
		n := newSrosInitTestNode("sr-2s", []*Component{
			{Slot: slotAName, Type: "cpm-2s"},
			{
				Slot: "1",
				Type: "xcm-2s",
				MDA:  MDAS{{Slot: 1, Type: "from-component"}},
			},
		})
		n.Cfg.Env = map[string]string{envNokiaSrosMDA + "_1": "from-env"}

		require.NoError(t, n.Init(n.Cfg))
		require.Len(t, n.componentNodes, 2)

		linecard := n.componentNodes[1].(*sros)
		assert.Equal(t, "from-env", linecard.Config().Env[envNokiaSrosMDA+"_1"])

		cfg := n.componentNodes[0].(*sros).generateComponentConfig(context.Background())
		assert.Contains(t, cfg, "/configure card 1 mda 1 mda-type from-env admin-state enable")
		assert.NotContains(t, cfg, "from-component")
	})

	t.Run("duplicate_component_slots_are_rejected_regardless_of_case", func(t *testing.T) {
		n := newSrosInitTestNode("sr-2s", []*Component{
			{Slot: "a"},
			{Slot: "A"},
		})

		err := n.checkComponentSlotsConfig()

		require.Error(t, err)
		assert.Contains(t, err.Error(), "duplicate")
	})

	t.Run("sfm_sets_container_env", func(t *testing.T) {
		n := newSrosInitTestNode("sr-1", nil)
		kindSpecificConfig.Of(n.Cfg).SFM = "m-sfm6-7/12"

		require.NoError(t, n.Init(n.Cfg))
		assert.Equal(t, "m-sfm6-7/12", n.Cfg.Env[envNokiaSrosSFM])
	})

	t.Run("single_slot_integrated_allows_card_type_override", func(t *testing.T) {
		n := newSrosInitTestNode("ixr-e2n", []*Component{
			{Slot: slotAName, Type: "cpm-ixr-e2n/imm4-sfp+4-sfp+"},
		})

		require.NoError(t, n.Init(n.Cfg))
		assert.Equal(t, "cpm-ixr-e2n/imm4-sfp+4-sfp+", n.Cfg.Env[envNokiaSrosCard])
		assert.Empty(t, n.generateComponentConfig(context.Background()))
	})

	t.Run("integrated_rejects_invalid_slot", func(t *testing.T) {
		n := newSrosInitTestNode("ixr-e2", []*Component{
			{Slot: slotBName, Type: "cpm-ixr-e2"},
		})

		err := n.Init(n.Cfg)

		require.Error(t, err)
		assert.Contains(t, err.Error(), "expected no slot, or slot A")
	})

	t.Run("distributed_node_still_uses_components", func(t *testing.T) {
		n := newSrosInitTestNode("sr-2s", []*Component{
			{Slot: slotAName, Type: "cpm-2s"},
			{Slot: "1", Type: "xcm-2s"},
		})

		err := n.Init(n.Cfg)

		require.NoError(t, err)
		assert.False(t, n.isStandaloneNode())
		assert.Len(t, n.componentNodes, 2)
	})
}

func newSrosComponentConfigTestNode(
	nodeType string,
	env map[string]string,
	components []*Component,
) *sros {
	if env == nil {
		env = map[string]string{}
	}

	n := &sros{}
	n.DefaultNode = *clabnodes.NewDefaultNode(n)
	n.Cfg = &clabtypes.NodeConfig{
		ShortName: "n1",
		LongName:  "clab-test-n1",
		NodeType:  nodeType,
		Env:       env,
	}
	kindSpecificConfig.Of(n.Cfg).Components = components
	return n
}

func newSrosInitTestNode(nodeType string, components []*Component) *sros {
	issueCert := false
	n := &sros{}
	n.Cfg = &clabtypes.NodeConfig{
		ShortName:   "n1",
		LongName:    "clab-test-n1",
		Fqdn:        "n1.clab-test.io",
		NodeType:    nodeType,
		Env:         map[string]string{},
		Sysctls:     map[string]string{},
		Certificate: &clabtypes.CertificateConfig{Issue: &issueCert},
	}
	kindSpecificConfig.Of(n.Cfg).Components = components
	return n
}

func TestInitDoesNotMutateDefaultEnv(t *testing.T) {
	want := maps.Clone(srosEnv)

	a := newSrosInitTestNode("sr-1", nil)
	require.NoError(t, a.Init(a.Cfg))
	b := newSrosInitTestNode("ixr-r6", nil)
	b.Cfg.ShortName = "n2"
	require.NoError(t, b.Init(b.Cfg))

	assert.Equal(t, want, srosEnv)
	assert.Equal(t, "sr-1", a.Cfg.Env[envNokiaSrosChassis])
	assert.Equal(t, "ixr-r6", b.Cfg.Env[envNokiaSrosChassis])
}

func TestDistributedComponentsUseNetnsContainer(t *testing.T) {
	components := []*Component{
		{Slot: slotAName},
		{Slot: "2"},
		{Slot: slotBName},
		{Slot: "1"},
	}
	n := newSrosInitTestNode("sr-14s", components)
	n.Cfg.Image = "nokia_srsim:test"
	n.Cfg.RestartPolicy = "unless-stopped"
	n.Cfg.MgmtIPv4Address = "172.20.20.10"
	n.Cfg.Labels = map[string]string{clabconstants.Containerlab: "test"}

	require.NoError(t, n.Init(n.Cfg))
	require.NotNil(t, n.netnsNode)
	assert.Equal(t, "n1-netns", n.netnsNode.Config().ShortName)
	assert.Equal(t, "clab-test-n1-netns", n.netnsNode.Config().LongName)
	assert.Equal(t, n.Cfg.Image, n.netnsNode.Config().Image)
	assert.Equal(t, "unless-stopped", n.netnsNode.Config().RestartPolicy)
	assert.Equal(t, "true", n.netnsNode.Config().Labels[clabconstants.InternalNode])
	assert.Equal(t, "/bin/sh", n.netnsNode.Config().Entrypoint)
	assert.Equal(
		t,
		`-c "trap 'exit 0' TERM INT; sleep infinity & wait $!"`,
		n.netnsNode.Config().Cmd,
	)
	assert.Equal(t, "srsim-netns", n.netnsNode.Config().Labels[clabconstants.NodeType])
	assert.Empty(t, n.netnsNode.Config().Labels[clabconstants.ToolType])
	assert.Equal(t, n.Cfg.ShortName, n.netnsNode.Config().Labels[clabconstants.RootNodeName])
	assert.Equal(t, n.Cfg.MgmtIPv4Address, n.netnsNode.Config().MgmtIPv4Address)
	assert.Equal(t, n.Cfg.Sysctls, n.netnsNode.Config().Sysctls)
	assert.Empty(t, n.netnsNode.Config().Env)
	assert.Empty(t, n.netnsNode.Config().Binds)

	require.Len(t, n.componentNodes, len(components))
	for i, component := range n.componentNodes {
		assert.Equal(t, components[i].Slot, component.Config().Env[envNokiaSrosSlot])
		assert.Equal(t, "container:n1-netns", component.Config().NetworkMode)
		assert.Equal(t, n.Cfg.MgmtIPv4Address, component.Config().MgmtIPv4Address)
		assert.Nil(t, component.Config().DNS)
		assert.Nil(t, component.Config().PortBindings)
		assert.Equal(t, n.Cfg.Sysctls, component.Config().Sysctls)
	}
}

func TestDistributedHolderOnlyRemainsDiscoverableForDestroy(t *testing.T) {
	ctx := context.Background()
	ctrl := gomock.NewController(t)
	mockRuntime := clabmocksmockruntime.NewMockContainerRuntime(ctrl)
	n := newSrosInitTestNode("sr-14s", []*Component{
		{Slot: slotAName},
		{Slot: "1"},
	})

	require.NoError(t, n.Init(n.Cfg, clabnodes.WithRuntime(mockRuntime)))

	holder := clabruntime.GenericContainer{
		Names:  []string{n.netnsNode.Config().LongName},
		Labels: n.netnsNode.Config().Labels,
	}
	mockRuntime.EXPECT().ListContainers(ctx, []*clabtypes.GenericFilter{
		{FilterType: "name", Match: "clab-test-n1-a"},
	}).Return(nil, nil)
	mockRuntime.EXPECT().ListContainers(ctx, []*clabtypes.GenericFilter{
		{FilterType: "name", Match: n.netnsNode.Config().LongName},
	}).Return([]clabruntime.GenericContainer{holder}, nil)

	got, err := n.GetContainers(ctx)
	require.NoError(t, err)
	require.Equal(t, []clabruntime.GenericContainer{holder}, got)

	mockRuntime.EXPECT().
		GetContainerStatus(ctx, "clab-test-n1-a").
		Return(clabruntime.NotFound).
		AnyTimes()
	mockRuntime.EXPECT().
		GetContainerStatus(ctx, "clab-test-n1-1").
		Return(clabruntime.NotFound).
		AnyTimes()
	mockRuntime.EXPECT().
		GetContainerStatus(ctx, n.netnsNode.Config().LongName).
		Return(clabruntime.Running)
	mockRuntime.EXPECT().DeleteContainer(ctx, n.netnsNode.Config().LongName).Return(nil)

	require.NoError(t, n.Delete(ctx))
}

func TestDistributedDeleteAttemptsHolderAfterComponentError(t *testing.T) {
	ctx := context.Background()
	ctrl := gomock.NewController(t)
	mockRuntime := clabmocksmockruntime.NewMockContainerRuntime(ctrl)
	n := newSrosInitTestNode("sr-14s", []*Component{
		{Slot: slotAName},
		{Slot: "1"},
	})

	require.NoError(t, n.Init(n.Cfg, clabnodes.WithRuntime(mockRuntime)))

	component := clabmocksmocknodes.NewMockNode(ctrl)
	n.componentNodes = []clabnodes.Node{component}

	deleteErr := errors.New("component deletion failed")
	component.EXPECT().Delete(ctx).Return(deleteErr)
	component.EXPECT().GetContainerStatus(ctx).Return(clabruntime.NotFound)
	mockRuntime.EXPECT().
		GetContainerStatus(ctx, n.netnsNode.Config().LongName).
		Return(clabruntime.Running)
	mockRuntime.EXPECT().DeleteContainer(ctx, n.netnsNode.Config().LongName).Return(nil)

	require.ErrorIs(t, n.Delete(ctx), deleteErr)
}

func TestEnsureNetnsRunning(t *testing.T) {
	ctx := context.Background()

	t.Run("already running", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		runtime := clabmocksmockruntime.NewMockContainerRuntime(ctrl)
		n := newSrosInitTestNode("sr-14s", []*Component{
			{Slot: slotAName}, {Slot: "1"},
		})
		require.NoError(t, n.Init(n.Cfg, clabnodes.WithRuntime(runtime)))
		runtime.EXPECT().GetContainerStatus(ctx, n.netnsNode.Config().LongName).
			Return(clabruntime.Running)

		require.NoError(t, n.netnsNode.EnsureRunning(ctx, n.Cfg.ShortName))
	})

	t.Run("starts stopped holder", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		runtime := clabmocksmockruntime.NewMockContainerRuntime(ctrl)
		n := newSrosInitTestNode("sr-14s", []*Component{
			{Slot: slotAName}, {Slot: "1"},
		})
		require.NoError(t, n.Init(n.Cfg, clabnodes.WithRuntime(runtime)))
		runtime.EXPECT().GetContainerStatus(ctx, n.netnsNode.Config().LongName).
			Return(clabruntime.Stopped).Times(2)
		runtime.EXPECT().
			StartContainer(ctx, n.netnsNode.Config().LongName, gomock.Any()).
			Return(nil, nil)

		require.NoError(t, n.netnsNode.EnsureRunning(ctx, n.Cfg.ShortName))
	})

	t.Run("missing holder requires recreate", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		runtime := clabmocksmockruntime.NewMockContainerRuntime(ctrl)
		n := newSrosInitTestNode("sr-14s", []*Component{
			{Slot: slotAName}, {Slot: "1"},
		})
		require.NoError(t, n.Init(n.Cfg, clabnodes.WithRuntime(runtime)))
		runtime.EXPECT().GetContainerStatus(ctx, n.netnsNode.Config().LongName).
			Return(clabruntime.NotFound)

		err := n.netnsNode.EnsureRunning(ctx, n.Cfg.ShortName)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "recreate the node")
	})
}

func TestComponentMgmtEnv(t *testing.T) {
	dualStack := MgmtIP{
		IPv4: "172.20.20.10", IPv4pLen: 24, IPv4Gw: "172.20.20.1",
		IPv6: "3fff:172:20:20::10", IPv6pLen: 64, IPv6Gw: "3fff:172:20:20::1",
	}
	tests := []struct {
		name string
		ips  MgmtIP
		env  map[string]string
		want map[string]string
	}{
		{
			name: "dual stack runtime allocation", ips: dualStack,
			want: map[string]string{
				envSrosIPv4Active: "172.20.20.10/24", envSrosIPv6Active: "3fff:172:20:20::10/64",
				envSrosStaticRoutePrefix + "1": "0.0.0.0/0@172.20.20.1",
				envSrosStaticRoutePrefix + "2": "::/0@3fff:172:20:20::1",
			},
		},
		{
			name: "IPv4 without gateway", ips: MgmtIP{IPv4: "192.0.2.10", IPv4pLen: 27},
			want: map[string]string{envSrosIPv4Active: "192.0.2.10/27"},
		},
		{
			name: "IPv6 only",
			ips:  MgmtIP{IPv6: "2001:db8::10", IPv6pLen: 80, IPv6Gw: "2001:db8::1"},
			want: map[string]string{
				envSrosIPv6Active:              "2001:db8::10/80",
				envSrosStaticRoutePrefix + "2": "::/0@2001:db8::1",
			},
		},
		{name: "no management addresses"},
		{
			name: "explicit IPv4 opts out of both families", ips: dualStack,
			env:  map[string]string{envSrosIPv4Active: "192.0.2.2/24"},
			want: map[string]string{envSrosIPv4Active: "192.0.2.2/24"},
		},
		{
			name: "explicit IPv6", ips: dualStack,
			env:  map[string]string{envSrosIPv6Active: "2001:db8::2/64"},
			want: map[string]string{envSrosIPv6Active: "2001:db8::2/64"},
		},
		{
			name: "explicit route", ips: dualStack,
			env:  map[string]string{envSrosStaticRoutePrefix + "1": "192.0.2.0/24@172.20.20.9"},
			want: map[string]string{envSrosStaticRoutePrefix + "1": "192.0.2.0/24@172.20.20.9"},
		},
		{
			name: "empty explicit route still opts out", ips: dualStack,
			env:  map[string]string{envSrosStaticRoutePrefix + "CUSTOM": ""},
			want: map[string]string{envSrosStaticRoutePrefix + "CUSTOM": ""},
		},
		{
			name: "custom management interface", ips: dualStack,
			env:  map[string]string{"NOKIA_SROS_MGMT_IF": "eth9"},
			want: map[string]string{"NOKIA_SROS_MGMT_IF": "eth9"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			n := newSrosInitTestNode("sr-14s", []*Component{
				{Slot: slotAName, Env: tt.env}, {Slot: slotBName}, {Slot: "1"},
			})
			require.NoError(t, n.Init(n.Cfg))
			n.setComponentMgmtEnv(tt.ips)
			got := map[string]string{}
			for key, value := range n.componentNodes[0].Config().Env {
				isAddress := key == envSrosIPv4Active || key == envSrosIPv6Active
				isRoute := strings.HasPrefix(key, envSrosStaticRoutePrefix)
				if isAddress || isRoute || key == "NOKIA_SROS_MGMT_IF" {
					got[key] = value
				}
			}
			if tt.want == nil {
				assert.Empty(t, got)
			} else {
				assert.Equal(t, tt.want, got)
			}
			// A per-CPM override must not suppress automatic configuration for B.
			if tt.ips.IPv4 != "" {
				assert.Equal(t, fmt.Sprintf("%s/%d", tt.ips.IPv4, tt.ips.IPv4pLen),
					n.componentNodes[1].Config().Env[envSrosIPv4Active])
			}
			assert.NotContains(t, n.componentNodes[2].Config().Env, envSrosIPv4Active)
			assert.NotContains(t, n.componentNodes[2].Config().Env, envSrosIPv6Active)
		})
	}
}

func TestComponentMgmtEnvOnlyCPMSlots(t *testing.T) {
	for _, slot := range []string{"A", "B", "a", "b", "1", "10", "", "C", "invalid"} {
		t.Run(slot, func(t *testing.T) {
			n := newSrosInitTestNode("sr-14s", []*Component{
				{Slot: slotAName}, {Slot: "1"},
			})
			require.NoError(t, n.Init(n.Cfg))
			env := n.componentNodes[0].Config().Env
			env[envNokiaSrosSlot] = slot

			n.setComponentMgmtEnv(MgmtIP{
				IPv4: "192.0.2.10", IPv4pLen: 24, IPv4Gw: "192.0.2.1",
				IPv6: "2001:db8::10", IPv6pLen: 64, IPv6Gw: "2001:db8::1",
			})

			wantMgmt := slot == "A" || slot == "B" || slot == "a" || slot == "b"
			for _, key := range []string{
				envSrosIPv4Active, envSrosIPv6Active,
				envSrosStaticRoutePrefix + "1", envSrosStaticRoutePrefix + "2",
			} {
				_, present := env[key]
				assert.Equal(t, wantMgmt, present, key)
			}
		})
	}
}

func TestDistributedNetnsLookupAndMgmtIPs(t *testing.T) {
	ctx := context.Background()
	ctrl := gomock.NewController(t)
	runtime := clabmocksmockruntime.NewMockContainerRuntime(ctrl)
	n := newSrosInitTestNode("sr-2s", []*Component{
		{Slot: slotAName},
		{Slot: "1"},
	})
	require.NoError(t, n.Init(n.Cfg, clabnodes.WithRuntime(runtime)))

	runtime.EXPECT().GetNSPath(ctx, "clab-test-n1-netns").Return("/proc/123/ns/net", nil)
	nsPath, err := n.GetNSPath(ctx)
	require.NoError(t, err)
	assert.Equal(t, "/proc/123/ns/net", nsPath)

	runtime.EXPECT().
		ListContainers(gomock.Any(), gomock.Any()).
		Return([]clabruntime.GenericContainer{{
			ID: "holder-id",
			NetworkSettings: clabruntime.GenericMgmtIPs{
				IPv4addr: "172.20.20.10",
				IPv4pLen: 24,
				IPv4Gw:   "172.20.20.1",
				IPv6addr: "3fff:172:20:20::10",
				IPv6pLen: 64,
				IPv6Gw:   "3fff:172:20:20::1",
			},
		}}, nil)

	ips, err := n.distNodeMgmtIPs(ctx)
	require.NoError(t, err)
	assert.Equal(t, "172.20.20.10", ips.IPv4)
	assert.Equal(t, "3fff:172:20:20::10", ips.IPv6)
	assert.Equal(t, "holder-id", ips.ContainerID)
	assert.Equal(t, "172.20.20.1", ips.IPv4Gw)
	assert.Equal(t, "3fff:172:20:20::1", ips.IPv6Gw)
}

func TestNamespaceNodeUsesDefaultLifecycle(t *testing.T) {
	ctx := context.Background()
	ctrl := gomock.NewController(t)
	mockRuntime := clabmocksmockruntime.NewMockContainerRuntime(ctrl)
	n := newSrosInitTestNode("sr-14s", []*Component{
		{Slot: slotAName}, {Slot: "1"},
	})
	require.NoError(t, n.Init(n.Cfg, clabnodes.WithRuntime(mockRuntime)))

	holder := n.netnsNode
	require.IsType(t, &clabnodes.NetnsHolder{}, holder)
	require.Same(t, mockRuntime, holder.GetRuntime())
	mockRuntime.EXPECT().CreateContainer(ctx, holder.Config()).Return("holder-id", nil)
	mockRuntime.EXPECT().StartContainer(ctx, "holder-id", gomock.Any()).Return(nil, nil)
	require.NoError(t, holder.Deploy(ctx, nil))

	mockRuntime.EXPECT().GetNSPath(ctx, holder.Config().LongName).Return("/proc/123/ns/net", nil)
	nsPath, err := n.GetNSPath(ctx)
	require.NoError(t, err)
	require.Equal(t, "/proc/123/ns/net", nsPath)

	mockRuntime.EXPECT().
		GetContainerStatus(ctx, holder.Config().LongName).
		Return(clabruntime.Running)
	mockRuntime.EXPECT().DeleteContainer(ctx, holder.Config().LongName).Return(nil)
	require.NoError(t, holder.Delete(ctx))
}

func TestDeployFabricUsesResolvedManagementAddresses(t *testing.T) {
	ctx := context.Background()
	ctrl := gomock.NewController(t)
	mockRuntime := clabmocksmockruntime.NewMockContainerRuntime(ctrl)
	n := newSrosInitTestNode("sr-14s", []*Component{
		{Slot: slotAName}, {Slot: "1"},
	})
	require.NoError(t, n.Init(n.Cfg, clabnodes.WithRuntime(mockRuntime)))

	n.Cfg.MgmtIPv4Address = "172.20.20.10"
	n.Cfg.MgmtIPv4AddressAuto = true
	n.Cfg.MgmtIPv4PrefixLength = 24
	n.Cfg.MgmtIPv4Gateway = "172.20.20.1"
	n.Cfg.MgmtIPv6Address = "3fff:172:20:20::10"
	n.Cfg.MgmtIPv6AddressAuto = true
	n.Cfg.MgmtIPv6PrefixLength = 64
	n.Cfg.MgmtIPv6Gateway = "3fff:172:20:20::1"

	var components []clabnodes.Node
	for _, slot := range []string{slotAName, "1"} {
		component := clabmocksmocknodes.NewMockNode(ctrl)
		component.EXPECT().Config().Return(&clabtypes.NodeConfig{
			Env: map[string]string{envNokiaSrosSlot: slot},
		}).AnyTimes()
		component.EXPECT().GetShortName().Return("n1-" + strings.ToLower(slot)).AnyTimes()
		component.EXPECT().PreDeploy(ctx, gomock.Any()).Return(nil)
		component.EXPECT().Deploy(ctx, gomock.Any()).Return(nil)
		components = append(components, component)
	}
	n.componentNodes = components

	mockRuntime.EXPECT().
		CreateContainer(ctx, gomock.Any()).
		DoAndReturn(func(_ context.Context, cfg *clabtypes.NodeConfig) (string, error) {
			assert.Equal(t, n.Cfg.MgmtIPv4Address, cfg.MgmtIPv4Address)
			assert.Equal(t, n.Cfg.MgmtIPv4AddressAuto, cfg.MgmtIPv4AddressAuto)
			assert.Equal(t, n.Cfg.MgmtIPv4PrefixLength, cfg.MgmtIPv4PrefixLength)
			assert.Equal(t, n.Cfg.MgmtIPv4Gateway, cfg.MgmtIPv4Gateway)
			assert.Equal(t, n.Cfg.MgmtIPv6Address, cfg.MgmtIPv6Address)
			assert.Equal(t, n.Cfg.MgmtIPv6AddressAuto, cfg.MgmtIPv6AddressAuto)
			assert.Equal(t, n.Cfg.MgmtIPv6PrefixLength, cfg.MgmtIPv6PrefixLength)
			assert.Equal(t, n.Cfg.MgmtIPv6Gateway, cfg.MgmtIPv6Gateway)
			return "holder-id", nil
		})
	mockRuntime.EXPECT().StartContainer(ctx, "holder-id", gomock.Any()).Return(nil, nil)
	mockRuntime.EXPECT().
		ListContainers(gomock.Any(), gomock.Any()).
		Return([]clabruntime.GenericContainer{{
			ID: "holder-id",
			NetworkSettings: clabruntime.GenericMgmtIPs{
				IPv4addr: n.Cfg.MgmtIPv4Address,
				IPv4pLen: n.Cfg.MgmtIPv4PrefixLength,
				IPv4Gw:   n.Cfg.MgmtIPv4Gateway,
				IPv6addr: n.Cfg.MgmtIPv6Address,
				IPv6pLen: n.Cfg.MgmtIPv6PrefixLength,
				IPv6Gw:   n.Cfg.MgmtIPv6Gateway,
			},
		}}, nil)

	require.NoError(t, n.deployFabric(ctx, nil))
}

func TestNamespaceNodeOnlyForDistributedComponents(t *testing.T) {
	tests := []struct {
		name       string
		nodeType   string
		components []*Component
		env        map[string]string
		wantHolder bool
	}{
		{name: "integrated", nodeType: "sr-1"},
		{
			name: "integrated component override", nodeType: "sr-1",
			components: []*Component{{Slot: slotAName}},
		},
		{
			name: "explicit distributed card", nodeType: "sr-14s",
			env: map[string]string{envNokiaSrosSlot: slotAName},
		},
		{
			name: "distributed components", nodeType: "sr-14s",
			components: []*Component{{Slot: slotAName}, {Slot: "1"}},
			wantHolder: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			n := newSrosInitTestNode(tt.nodeType, tt.components)
			if tt.env != nil {
				n.Cfg.Env = tt.env
			}
			require.NoError(t, n.Init(n.Cfg))
			if tt.wantHolder {
				require.NotNil(t, n.netnsNode)
			} else {
				require.Nil(t, n.netnsNode)
			}
		})
	}
}

func TestWithoutComponentsDoesNotUseNamespaceHolder(t *testing.T) {
	for _, tt := range []struct {
		name       string
		nodeType   string
		slot       string
		components []*Component
	}{
		{name: "integrated without components", nodeType: "sr-1"},
		{name: "integrated empty components", nodeType: "sr-1", components: []*Component{}},
		{name: "explicit CPM A", nodeType: "sr-14s", slot: "A"},
		{name: "explicit CPM B", nodeType: "sr-14s", slot: "B"},
		{name: "explicit line card", nodeType: "sr-14s", slot: "1"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			ctrl := gomock.NewController(t)
			runtime := clabmocksmockruntime.NewMockContainerRuntime(ctrl)
			n := newSrosInitTestNode(tt.nodeType, tt.components)
			if tt.slot != "" {
				n.Cfg.Env[envNokiaSrosSlot] = tt.slot
			}
			require.NoError(t, n.Init(n.Cfg, clabnodes.WithRuntime(runtime)))
			require.Nil(t, n.netnsNode)
			require.Empty(t, n.componentNodes)
			assert.Empty(t, n.Cfg.NetworkMode)

			// Only the SR-SIM container may be created, started, queried or deleted.
			// Any additional runtime call for a holder fails the mock expectations.
			runtime.EXPECT().CreateContainer(ctx, n.Cfg).Return("srsim-id", nil)
			runtime.EXPECT().StartContainer(ctx, "srsim-id", gomock.Any()).Return(nil, nil)
			require.NoError(t, n.Deploy(ctx, nil))
			runtime.EXPECT().GetNSPath(ctx, n.Cfg.LongName).Return("/proc/123/ns/net", nil)
			nsPath, err := n.GetNSPath(ctx)
			require.NoError(t, err)
			assert.Equal(t, "/proc/123/ns/net", nsPath)
			runtime.EXPECT().GetContainerStatus(ctx, n.Cfg.LongName).Return(clabruntime.Running)
			runtime.EXPECT().DeleteContainer(ctx, n.Cfg.LongName).Return(nil)
			require.NoError(t, n.Delete(ctx))
			require.Nil(t, n.netnsNode)
		})
	}
}

func TestDistributedComponentNodes(t *testing.T) {
	tests := map[string]struct {
		nodeType   string
		components []*Component
		want       bool
	}{
		"standalone_without_components": {
			nodeType: "sr-1",
		},
		"integrated_with_component": {
			nodeType: "ixr-r6",
			components: []*Component{
				{Slot: slotBName, Type: "cpiom-ixr-r6", MDA: MDAS{{Slot: 3, Type: "m20-1g-csfp"}}},
			},
		},
		"distributed_chassis_single_cpm": {
			nodeType:   "sr-2s",
			components: []*Component{{Slot: slotAName, Type: "cpm-2s"}},
		},
		"distributed_chassis_cpm_and_linecard": {
			nodeType: "sr-2s",
			components: []*Component{
				{Slot: slotAName, Type: "cpm-2s"},
				{Slot: "1", Type: "xcm-2s"},
			},
			want: true,
		},
		"distributed_chassis_dual_cpm": {
			nodeType:   "sr-7",
			components: []*Component{{Slot: slotAName}, {Slot: slotBName}},
			want:       true,
		},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			n := newSrosInitTestNode(tc.nodeType, tc.components)
			require.NoError(t, n.Init(n.Cfg))
			assert.Equal(t, tc.want, len(n.componentNodes) > 0)
		})
	}
}

func TestComputeDiffComponents(t *testing.T) {
	chassis := func(components ...*Component) *clabtypes.NodeConfig {
		kc := &KindSpecificConfig{GenComponentConfig: true, Components: components}
		return &clabtypes.NodeConfig{Kind: "nokia_srsim", NodeType: "sr-2s", KindSpecificConfig: kc}
	}

	tests := map[string]struct {
		old, new *clabtypes.NodeConfig
		want     bool
	}{
		"same_components": {
			old: chassis(
				&Component{Slot: "A", Type: "cpm-2s"},
				&Component{Slot: "1", Type: "xcm-2s"},
			),
			new: chassis(
				&Component{Slot: "A", Type: "cpm-2s"},
				&Component{Slot: "1", Type: "xcm-2s"},
			),
		},
		"reordered_components": {
			old: chassis(
				&Component{Slot: "A", Type: "cpm-2s"},
				&Component{Slot: "1", Type: "xcm-2s"},
			),
			new: chassis(
				&Component{Slot: "1", Type: "xcm-2s"},
				&Component{Slot: "A", Type: "cpm-2s"},
			),
		},
		"slot_case_only": {
			old: chassis(&Component{Slot: "a", Type: "cpm-2s"}),
			new: chassis(&Component{Slot: "A", Type: "cpm-2s"}),
		},
		"card_type_changed": {
			old:  chassis(&Component{Slot: "1", Type: "xcm-2s"}),
			new:  chassis(&Component{Slot: "1", Type: "xcm-1s"}),
			want: true,
		},
		"component_added": {
			old: chassis(&Component{Slot: "A", Type: "cpm-2s"}),
			new: chassis(
				&Component{Slot: "A", Type: "cpm-2s"},
				&Component{Slot: "1", Type: "xcm-2s"},
			),
			want: true,
		},
		"other_key_changed": {
			old: chassis(&Component{Slot: "A", Type: "cpm-2s"}),
			new: func() *clabtypes.NodeConfig {
				c := chassis(&Component{Slot: "A", Type: "cpm-2s"})
				c.KindSpecificConfig.(*KindSpecificConfig).SFM = "sfm-2s"
				return c
			}(),
			want: true,
		},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			n := &sros{}
			n.DefaultNode = *clabnodes.NewDefaultNode(n)

			diff := n.ComputeDiff(tc.old, tc.new)
			assert.Equal(
				t,
				tc.want,
				slices.Contains(diff.Fields, "KindSpecificConfig"),
				"fields %v",
				diff.Fields,
			)
		})
	}
}

// Sub-nodes must use the parent's runtime, which is bound to the parent's management network.
func TestDistributedSubNodesUseParentRuntime(t *testing.T) {
	rt := clabmocksmockruntime.NewMockContainerRuntime(gomock.NewController(t))
	rt.EXPECT().Mgmt().Return(&clabtypes.MgmtNet{Network: "oob"}).AnyTimes()

	n := newSrosInitTestNode("sr-14s", []*Component{{Slot: slotAName}, {Slot: "1"}})
	n.Cfg.MgmtNet = "oob"
	require.NoError(t, n.Init(n.Cfg, clabnodes.WithRuntime(rt)))

	require.NotNil(t, n.netnsNode)
	assert.Same(t, rt, n.netnsNode.GetRuntime())
	assert.Equal(t, "oob", n.netnsNode.Config().MgmtNet)
	require.Len(t, n.componentNodes, 2)
	for _, c := range n.componentNodes {
		assert.Same(t, rt, c.GetRuntime(), "component %s", c.Config().ShortName)
	}
}
