// Copyright 2020 Nokia
// Licensed under the BSD 3-Clause License.
// SPDX-License-Identifier: BSD-3-Clause

package cmd

import (
	"slices"
	"testing"

	clablabruntime "github.com/srl-labs/containerlab/labruntime"
)

// TestGraphWantsRootPrivs verifies that graph asks for root privileges only for the built-in
// page of a lab it looks at: a custom template and its static files are read as the invoking
// user.
func TestGraphWantsRootPrivs(t *testing.T) {
	tests := map[string]struct {
		graph   GraphOptions
		runtime string
		want    bool
	}{
		"built-in page":   {want: true},
		"podman":          {runtime: "podman", want: true},
		"offline":         {graph: GraphOptions{Offline: true}},
		"dot":             {graph: GraphOptions{GenerateDotFile: true}},
		"mermaid":         {graph: GraphOptions{GenerateMermaid: true}},
		"drawio":          {graph: GraphOptions{GenerateDrawIO: true}},
		"custom template": {graph: GraphOptions{Template: "page.html"}},
		"custom template and static files": {
			graph: GraphOptions{Template: "page.html", StaticDirectory: "static"},
		},
		"lab runtime": {runtime: clablabruntime.ClabernetesRuntimeName},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			o := &Options{Global: &GlobalOptions{Runtime: tt.runtime}, Graph: &tt.graph}

			if got := graphWantsRootPrivs(o); got != tt.want {
				t.Errorf("graphWantsRootPrivs() = %v, want %v", got, tt.want)
			}
		})
	}
}

// TestGraphDropNodeFilter verifies that the node filter is dropped for the built-in page only,
// which draws the whole topology definition and needs the state of the whole lab for it.
func TestGraphDropNodeFilter(t *testing.T) {
	tests := map[string]struct {
		graph GraphOptions
		want  []string
	}{
		"built-in page":         {},
		"built-in page offline": {graph: GraphOptions{Offline: true}},
		"custom template": {
			graph: GraphOptions{Template: "page.html"},
			want:  []string{"l1"},
		},
		"dot":     {graph: GraphOptions{GenerateDotFile: true}, want: []string{"l1"}},
		"mermaid": {graph: GraphOptions{GenerateMermaid: true}, want: []string{"l1"}},
		"drawio":  {graph: GraphOptions{GenerateDrawIO: true}, want: []string{"l1"}},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			o := &Options{
				Global: &GlobalOptions{},
				Graph:  &tt.graph,
				Filter: &FilterOptions{NodeFilter: []string{"l1"}},
			}

			graphDropNodeFilter(o)

			if got := o.Filter.NodeFilter; !slices.Equal(got, tt.want) {
				t.Errorf("node filter = %v, want %v", got, tt.want)
			}
		})
	}
}
