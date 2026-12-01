// Copyright 2020 Nokia
// Licensed under the BSD 3-Clause License.
// SPDX-License-Identifier: BSD-3-Clause

package core

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"testing"

	clabconstants "github.com/srl-labs/containerlab/constants"
	clabruntime "github.com/srl-labs/containerlab/runtime"
)

// TestLabeledGraphStateNodes verifies which containers of a lab make it into the lab state,
// under which name, and where their management addresses come from.
func TestLabeledGraphStateNodes(t *testing.T) {
	containers := []clabruntime.GenericContainer{
		{
			State:           "running",
			Status:          "Up 5 minutes (healthy)",
			Labels:          map[string]string{clabconstants.NodeName: "client"},
			NetworkSettings: clabruntime.GenericMgmtIPs{IPv4addr: "172.20.20.2", IPv4pLen: 24},
		},
		{
			State:  "exited",
			Status: "Exited (137) 2 minutes ago",
			Labels: map[string]string{clabconstants.NodeName: "server"},
		},
		// a node that leaves its network namespace to an internal container
		{
			State:  "running",
			Labels: map[string]string{clabconstants.NodeName: "srl"},
		},
		{
			State: "running",
			Labels: map[string]string{
				clabconstants.NodeName:     "srl-netns",
				clabconstants.RootNodeName: "srl",
				clabconstants.InternalNode: "true",
			},
			NetworkSettings: clabruntime.GenericMgmtIPs{
				IPv4addr: "172.20.20.3",
				IPv6addr: "3fff:172:20:20::3",
			},
		},
		// a distributed node: one container for each component
		{
			State: "running",
			Labels: map[string]string{
				clabconstants.NodeName:     "sr-a",
				clabconstants.RootNodeName: "sr",
			},
		},
		{
			State: "exited",
			Labels: map[string]string{
				clabconstants.NodeName:     "sr-1",
				clabconstants.RootNodeName: "sr",
			},
		},
		{
			State: "running",
			Labels: map[string]string{
				clabconstants.NodeName:     "sr-netns",
				clabconstants.RootNodeName: "sr",
				clabconstants.InternalNode: "true",
			},
			NetworkSettings: clabruntime.GenericMgmtIPs{IPv4addr: "172.20.20.4"},
		},
		// a tool attached to the lab is not a node of it
		{
			State: "running",
			Labels: map[string]string{
				clabconstants.NodeName: "sshx",
				clabconstants.ToolType: "sshx",
			},
		},
		{State: "running", Labels: map[string]string{}},
	}

	nodes, listed := (&CLab{}).labeledGraphStateNodes(context.Background(), containers)

	wantNodes := []GraphStateNode{
		{
			Name:        "client",
			State:       "running",
			Status:      "Up 5 minutes (healthy)",
			IPv4Address: "172.20.20.2",
		},
		{Name: "server", State: "exited", Status: "Exited (137) 2 minutes ago"},
		{
			Name:        "srl",
			State:       "running",
			IPv4Address: "172.20.20.3",
			IPv6Address: "3fff:172:20:20::3",
		},
		{Name: "sr-a", State: "running", IPv4Address: "172.20.20.4"},
		{Name: "sr-1", State: "exited", IPv4Address: "172.20.20.4"},
	}

	if !reflect.DeepEqual(nodes, wantNodes) {
		t.Errorf("nodes = %+v, want %+v", nodes, wantNodes)
	}

	wantListed := map[string]struct{}{"client": {}, "server": {}, "srl": {}, "sr": {}}
	if !reflect.DeepEqual(listed, wantListed) {
		t.Errorf("listed nodes = %v, want %v", listed, wantListed)
	}
}

// TestGraphHandlerState verifies what the page and the state endpoint give the viewer for a
// lab that is deployed, not deployed, not looked at, or cannot be read.
func TestGraphHandlerState(t *testing.T) {
	deployed := &GraphState{Nodes: []GraphStateNode{
		{
			Name:        "client",
			State:       "running",
			IPv4Address: "172.20.20.2",
			Interfaces:  []GraphStateInterface{{Name: "eth1", State: "up"}},
		},
		{Name: "server", State: "exited"},
	}}

	const deployedBody = `{"nodes":[{"name":"client","state":"running","ipv4Address":` +
		`"172.20.20.2","interfaces":[{"name":"eth1","state":"up"}]},` +
		`{"name":"server","state":"exited"}]}`

	tests := map[string]struct {
		// offline leaves the handler without a state function
		offline  bool
		state    *GraphState
		err      error
		wantCode int
		wantBody string
	}{
		"deployed":     {state: deployed, wantCode: http.StatusOK, wantBody: deployedBody},
		"not deployed": {wantCode: http.StatusOK, wantBody: "null"},
		"offline":      {offline: true, wantCode: http.StatusOK, wantBody: "null"},
		"unreadable": {
			err:      errors.New("no container runtime"),
			wantCode: http.StatusInternalServerError,
		},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			var state graphStateFunc
			if !tt.offline {
				state = func(context.Context) (*GraphState, error) { return tt.state, tt.err }
			}

			handler, err := graphHandler("", "", TopoData{Name: "graphtest"}, state)
			if err != nil {
				t.Fatalf("graphHandler() error = %v", err)
			}

			// the page asks for the state only when there is one to look at
			page := graphGet(t, handler, "/").Body.String()
			if got := strings.Contains(
				page,
				`runtime-src="`+graphStatePath+`"`,
			); got == tt.offline {
				t.Errorf("page names a state source = %v, offline = %v:\n%s", got, tt.offline, page)
			}

			rec := graphGet(t, handler, graphStatePath)
			if rec.Code != tt.wantCode {
				t.Fatalf("GET %s = %d, want %d", graphStatePath, rec.Code, tt.wantCode)
			}

			if tt.wantCode != http.StatusOK {
				return
			}

			if got := rec.Header().Get("Content-Type"); got != "application/json" {
				t.Errorf("content type = %q, want application/json", got)
			}

			if got := rec.Body.String(); got != tt.wantBody {
				t.Errorf("state = %s, want %s", got, tt.wantBody)
			}

			if !json.Valid(rec.Body.Bytes()) {
				t.Errorf("state is not valid JSON: %s", rec.Body.String())
			}
		})
	}
}

// TestGraphHandlerStateIsReadOnce verifies that the pages asking for the state at the same
// time share one look at the lab, and that a failed one is tried again.
func TestGraphHandlerStateIsReadOnce(t *testing.T) {
	reads := 0
	fail := true

	handler, err := graphHandler("", "", TopoData{}, func(context.Context) (*GraphState, error) {
		reads++

		if fail {
			return nil, errors.New("no container runtime")
		}

		return &GraphState{Nodes: []GraphStateNode{{Name: "client", State: "running"}}}, nil
	})
	if err != nil {
		t.Fatalf("graphHandler() error = %v", err)
	}

	if rec := graphGet(t, handler, graphStatePath); rec.Code != http.StatusInternalServerError {
		t.Fatalf("GET %s = %d, want %d", graphStatePath, rec.Code, http.StatusInternalServerError)
	}

	fail = false

	for range 3 {
		if rec := graphGet(t, handler, graphStatePath); rec.Code != http.StatusOK {
			t.Fatalf("GET %s = %d, want %d", graphStatePath, rec.Code, http.StatusOK)
		}
	}

	if reads != 2 {
		t.Errorf("the state was read %d times, want 2", reads)
	}
}
