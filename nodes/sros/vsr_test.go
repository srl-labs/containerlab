// Copyright 2026 Nokia
// Licensed under the BSD 3-Clause License.
// SPDX-License-Identifier: BSD-3-Clause

package sros

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	clablinks "github.com/srl-labs/containerlab/links"
	clabnodes "github.com/srl-labs/containerlab/nodes"
	clabtypes "github.com/srl-labs/containerlab/types"
)

func newVSR(mdas ...MDA) *sros {
	n := &sros{}
	n.DefaultNode = *clabnodes.NewDefaultNode(n)
	n.Cfg = &clabtypes.NodeConfig{
		ShortName: "v1",
		LongName:  "clab-test-v1",
		NodeType:  "vsr-i",
		Env:       map[string]string{},
	}

	kc := kindSpecificConfig.Of(n.Cfg)
	kc.GenComponentConfig = true

	if len(mdas) > 0 {
		kc.Components = []*Component{{MDA: mdas}}
	}

	return n
}

func TestVSRDetectedByNodeType(t *testing.T) {
	assert.True(t, newVSR().isVSRNode())

	n := newVSR()
	n.Cfg.NodeType = "sr-1"
	assert.False(t, n.isVSRNode())
}

func TestVSRMDAs(t *testing.T) {
	got, err := newVSR().vsrMDAs()
	require.NoError(t, err)
	assert.Equal(t, []string{"m20-v", "isa-tunnel-v"}, got)

	// the order of the entries does not matter, the slot does
	got, err = newVSR(
		MDA{Slot: 2, Type: "isa-tunnel-v"},
		MDA{Slot: 1, Type: "m20-v"},
	).vsrMDAs()
	require.NoError(t, err)
	assert.Equal(t, []string{"m20-v", "isa-tunnel-v"}, got)

	// the defaults provide the slots 1 and 2, so an MDA in slot 2 replaces the default
	got, err = newVSR(MDA{Slot: 2, Type: "m20-v"}).vsrMDAs()
	require.NoError(t, err)
	assert.Equal(t, []string{"m20-v", "m20-v"}, got)

	// slot 3 is missing
	_, err = newVSR(MDA{Slot: 4, Type: "m20-v"}).vsrMDAs()
	assert.ErrorContains(t, err, "consecutive")

	_, err = newVSR(MDA{Slot: 1, Type: "m3-v"}).vsrMDAs()
	assert.ErrorContains(t, err, "invalid MDA type")
}

func TestVSRMappedInterfaceName(t *testing.T) {
	n := newVSR(
		MDA{Slot: 1, Type: "m20-v"},
		MDA{Slot: 2, Type: "m20-v"},
		MDA{Slot: 3, Type: "isa-tunnel-v"},
	)

	for in, want := range map[string]string{"1/1/1": "eth1", "1/1/20": "eth20", "1/2/1": "eth21"} {
		got, err := n.GetMappedInterfaceName(in)
		require.NoError(t, err, in)
		assert.Equal(t, want, got, in)
	}

	for _, in := range []string{"1/3/1", "1/4/1", "2/1/1", "1/1/21", "1/1/c1/1"} {
		_, err := n.GetMappedInterfaceName(in)
		assert.Error(t, err, in)
	}
}

func TestVSRAddEndpointAndCheck(t *testing.T) {
	n := newVSR(MDA{Slot: 1, Type: "m20-v"})
	n.InterfaceRegexp = InterfaceRegexp
	n.OverwriteNode = n

	for _, name := range []string{"1/1/1", "eth2"} {
		require.NoError(t, n.AddEndpoint(
			clablinks.NewEndpointVeth(clablinks.NewEndpointGeneric(n, name, nil))))
	}

	assert.Equal(t, []string{"eth1", "eth2"}, n.endpointNames())
	assert.Equal(t, "1/1/1", n.Endpoints[0].GetIfaceAlias())
	assert.NoError(t, n.CheckInterfaceName())

	// a gap in the interfaces
	n.Endpoints = n.Endpoints[:0]
	require.NoError(t, n.AddEndpoint(
		clablinks.NewEndpointVeth(clablinks.NewEndpointGeneric(n, "eth2", nil))))
	assert.ErrorContains(t, n.CheckInterfaceName(), "contiguous")
}

func TestVSRComponentConfig(t *testing.T) {
	// the defaults of the vsr-i chassis type
	cfg := newVSR().generateComponentConfig(t.Context())
	assert.Contains(t, cfg, "/configure card 1 card-type iom-v admin-state enable\n")
	assert.Contains(t, cfg, "/configure card 1 mda 1 mda-type m20-v admin-state enable\n")
	assert.Contains(t, cfg, "/configure card 1 mda 2 mda-type isa-tunnel-v admin-state enable\n")

	// an MDA of the components replaces the default of its slot
	cfg = newVSR(MDA{Slot: 2, Type: "isa-aa-v"}).generateComponentConfig(t.Context())
	assert.Contains(t, cfg, "/configure card 1 mda 1 mda-type m20-v admin-state enable\n")
	assert.Contains(t, cfg, "/configure card 1 mda 2 mda-type isa-aa-v admin-state enable\n")
	assert.NotContains(t, cfg, "isa-tunnel-v")
}

func TestVSRMDAsFromEnv(t *testing.T) {
	n := newVSR()
	n.Cfg.Env["NOKIA_SROS_MDA_3"] = "m20-v"

	got, err := n.vsrMDAs()
	require.NoError(t, err)
	assert.Equal(t, []string{"m20-v", "isa-tunnel-v", "m20-v"}, got)
}
