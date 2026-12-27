// Copyright 2020 Nokia
// Licensed under the BSD 3-Clause License.
// SPDX-License-Identifier: BSD-3-Clause

package core

import (
	"context"
	"html"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	clablinks "github.com/srl-labs/containerlab/links"
	clabnodes "github.com/srl-labs/containerlab/nodes"
	clabnodesstate "github.com/srl-labs/containerlab/nodes/state"
	clabtypes "github.com/srl-labs/containerlab/types"

	"github.com/containernetworking/plugins/pkg/ns"
	"github.com/vishvananda/netlink"
)

// dotEdgeRe matches an undirected edge line in graphviz dot output, e.g.
// `node1--node2;` (gographviz may quote the node names).
var dotEdgeRe = regexp.MustCompile(`(?m)^\s*"?[^"\s]+"?\s*--\s*"?[^"\s;]+"?`)

// mermaidEdgeRe matches an edge line in mermaid flowchart output, e.g.
// `  node1---node2`.
var mermaidEdgeRe = regexp.MustCompile(`(?m)^\s+\S+---\S+\s*$`)

// graphTestNode is a minimal clablinks.Node implementation used to construct
// links in graph generation tests without standing up a real runtime.
type graphTestNode struct {
	name string
}

func (n *graphTestNode) GetShortName() string { return n.name }

func (*graphTestNode) AddLinkToContainer(
	_ context.Context,
	_ netlink.Link,
	_ func(ns.NetNS) error,
) error {
	return nil
}

func (*graphTestNode) AddEndpoint(_ clablinks.Endpoint) error { return nil }

func (*graphTestNode) AdoptEndpoint(_ clablinks.Endpoint) error { return nil }

func (*graphTestNode) ReleaseEndpoint(_ clablinks.Endpoint) error { return nil }

func (*graphTestNode) GetLinkEndpointType() clablinks.LinkEndpointType {
	return clablinks.LinkEndpointTypeVeth
}

func (*graphTestNode) GetEndpoints() []clablinks.Endpoint { return nil }

func (*graphTestNode) ExecFunction(_ context.Context, _ func(ns.NetNS) error) error {
	return nil
}

func (*graphTestNode) GetState() clabnodesstate.NodeState {
	return clabnodesstate.NodeState(0)
}

func (*graphTestNode) Delete(_ context.Context) error { return nil }

// newVethLink builds a real two-endpoint veth link between the named nodes.
func newVethLink(aNode, bNode string) clablinks.Link {
	l := clablinks.NewLinkVEth()
	l.Endpoints = []clablinks.Endpoint{
		clablinks.NewEndpointVeth(
			clablinks.NewEndpointGeneric(&graphTestNode{name: aNode}, "eth1", l),
		),
		clablinks.NewEndpointVeth(
			clablinks.NewEndpointGeneric(&graphTestNode{name: bNode}, "eth1", l),
		),
	}

	return l
}

// newDummyLink builds a real single-endpoint dummy link, mirroring the topology
// in https://github.com/srl-labs/containerlab/issues/3226.
func newDummyLink(node string) clablinks.Link {
	l := clablinks.NewLinkDummy()
	l.Endpoints = []clablinks.Endpoint{
		clablinks.NewEndpointDummy(
			clablinks.NewEndpointGeneric(&graphTestNode{name: node}, "eth1", l),
		),
	}

	return l
}

// newZeroEndpointLink builds a dummy link with no endpoints to exercise the
// defensive guard against links that report zero endpoints.
func newZeroEndpointLink() clablinks.Link {
	l := clablinks.NewLinkDummy()
	l.Endpoints = nil

	return l
}

// newGraphTestCLab returns a CLab wired with the provided links and a TopoPaths
// rooted in a temporary lab directory so the generators can write output files.
func newGraphTestCLab(t *testing.T, links map[int]clablinks.Link) *CLab {
	t.Helper()

	labDir := t.TempDir()
	topoFile := filepath.Join(labDir, "graphtest.clab.yml")
	if err := os.WriteFile(topoFile, []byte("name: graphtest\n"), 0o644); err != nil {
		t.Fatalf("failed to write temp topology file: %v", err)
	}

	tp, err := clabtypes.NewTopoPaths(topoFile, nil)
	if err != nil {
		t.Fatalf("failed to create TopoPaths: %v", err)
	}

	if err := tp.SetLabDir(labDir); err != nil {
		t.Fatalf("failed to set lab dir: %v", err)
	}

	return &CLab{
		Config:    &Config{Name: "graphtest"},
		TopoPaths: tp,
		Nodes:     map[string]clabnodes.Node{},
		Links:     links,
	}
}

// readGraphFile reads the single graph output file written under the lab's graph
// directory.
func readGraphFile(t *testing.T, c *CLab, ext string) string {
	t.Helper()

	data, err := os.ReadFile(c.TopoPaths.GraphFilename(ext))
	if err != nil {
		t.Fatalf("failed to read graph file: %v", err)
	}

	return string(data)
}

// TestGenerateDotGraphSkipsNonPointToPointLinks verifies that single- and
// zero-endpoint links no longer panic the dot generator (issue #3226) and emit
// no edge. The dot backend requires edge endpoints to be registered as graph
// nodes first, so node-to-node edges are covered by the mermaid test instead.
func TestGenerateDotGraphSkipsNonPointToPointLinks(t *testing.T) {
	tests := []struct {
		name  string
		links map[int]clablinks.Link
	}{
		{
			name:  "single dummy link",
			links: map[int]clablinks.Link{0: newDummyLink("node1")},
		},
		{
			name:  "zero endpoint link",
			links: map[int]clablinks.Link{0: newZeroEndpointLink()},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := newGraphTestCLab(t, tt.links)

			if err := c.GenerateDotGraph(context.Background()); err != nil {
				t.Fatalf("GenerateDotGraph returned error: %v", err)
			}

			out := readGraphFile(t, c, ".dot")
			if got := len(dotEdgeRe.FindAllString(out, -1)); got != 0 {
				t.Fatalf("dot graph edge count = %d, want 0\noutput:\n%s", got, out)
			}
		})
	}
}

func TestGenerateMermaidGraphSkipsNonPointToPointLinks(t *testing.T) {
	tests := []struct {
		name      string
		links     map[int]clablinks.Link
		wantEdges int
	}{
		{
			name:      "single veth link renders one edge",
			links:     map[int]clablinks.Link{0: newVethLink("node1", "node2")},
			wantEdges: 1,
		},
		{
			name:      "single dummy link renders no edge and does not panic",
			links:     map[int]clablinks.Link{0: newDummyLink("node1")},
			wantEdges: 0,
		},
		{
			name:      "zero endpoint link renders no edge and does not panic",
			links:     map[int]clablinks.Link{0: newZeroEndpointLink()},
			wantEdges: 0,
		},
		{
			name: "mixed veth and dummy links render only the veth edge",
			links: map[int]clablinks.Link{
				0: newVethLink("node1", "node2"),
				1: newDummyLink("node1"),
			},
			wantEdges: 1,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := newGraphTestCLab(t, tt.links)

			if err := c.GenerateMermaidGraph("TB"); err != nil {
				t.Fatalf("GenerateMermaidGraph returned error: %v", err)
			}

			out := readGraphFile(t, c, ".mermaid")
			got := len(mermaidEdgeRe.FindAllString(out, -1))
			if got != tt.wantEdges {
				t.Fatalf(
					"mermaid graph edge count = %d, want %d\noutput:\n%s",
					got,
					tt.wantEdges,
					out,
				)
			}
		})
	}
}

func TestDrawioBindMount(t *testing.T) {
	tests := []struct {
		runtimeName string
		want        string
	}{
		{runtimeName: "docker", want: "/tmp/topology:/data"},
		{runtimeName: "podman", want: "/tmp/topology:/data:z"},
	}

	for _, tt := range tests {
		t.Run(tt.runtimeName, func(t *testing.T) {
			if got := drawioBindMount("/tmp/topology", tt.runtimeName); got != tt.want {
				t.Fatalf("drawioBindMount() = %q, want %q", got, tt.want)
			}
		})
	}
}

// graphGet returns the response the graph handler gives for a path.
func graphGet(t *testing.T, handler http.Handler, path string) *httptest.ResponseRecorder {
	t.Helper()

	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, http.NoBody)
	handler.ServeHTTP(rec, req)

	return rec
}

// TestGraphHandlerDefaultPage verifies that the default page hands the topology and the
// annotations to the viewer unchanged, however hostile their content is to HTML.
func TestGraphHandlerDefaultPage(t *testing.T) {
	topoD := TopoData{
		Name:        "graphtest",
		Topology:    "name: graphtest # </pre><script>alert(1)</script> & \"quotes\"\n",
		Annotations: `{"freeTextAnnotations":[{"text":"a \"<b>\" & c"}]}`,
		Filename:    "graphtest.clab.yml",
	}

	handler, err := graphHandler("", "", topoD, nil)
	if err != nil {
		t.Fatalf("graphHandler() error = %v", err)
	}

	rec := graphGet(t, handler, "/")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET / = %d, want %d", rec.Code, http.StatusOK)
	}

	page := rec.Body.String()

	for _, tt := range []struct {
		name string
		re   string
		want string
	}{
		{name: "topology", re: `(?s)<pre>(.*?)</pre>`, want: topoD.Topology},
		{name: "annotations", re: `annotations="([^"]*)"`, want: topoD.Annotations},
		{name: "filename", re: `filename="([^"]*)"`, want: topoD.Filename},
	} {
		m := regexp.MustCompile(tt.re).FindStringSubmatch(page)
		if m == nil {
			t.Fatalf("no %s in the page:\n%s", tt.name, page)
		}

		if got := html.UnescapeString(m[1]); got != tt.want {
			t.Errorf("%s read back from the page = %q, want %q", tt.name, got, tt.want)
		}
	}

	if strings.Contains(page, "<script>alert(1)</script>") {
		t.Errorf("topology content is not escaped in the page:\n%s", page)
	}
}

// TestGraphHandlerDefaultPageWithoutAnnotations verifies that a topology without an
// annotations file is not given an empty layout, which the viewer would reject.
func TestGraphHandlerDefaultPageWithoutAnnotations(t *testing.T) {
	handler, err := graphHandler(
		"",
		"",
		TopoData{Name: "graphtest", Topology: "name: graphtest\n"},
		nil,
	)
	if err != nil {
		t.Fatalf("graphHandler() error = %v", err)
	}

	if page := graphGet(t, handler, "/").Body.String(); strings.Contains(page, "annotations=") {
		t.Errorf("page has an annotations attribute without annotations:\n%s", page)
	}
}

// TestGraphHandlerServesViewer verifies that every file the default page and the viewer
// frame load is embedded, which a partial update of the vendored viewer would break.
func TestGraphHandlerServesViewer(t *testing.T) {
	handler, err := graphHandler("", "", TopoData{}, nil)
	if err != nil {
		t.Fatalf("graphHandler() error = %v", err)
	}

	const viewerDir = "/static/viewer/"

	refRe := regexp.MustCompile(`(?:src|href|url)[=(]"?(\.?/[^")]+)`)
	paths := map[string]string{viewerDir + "viewer.html": "text/html"}

	for _, m := range refRe.FindAllStringSubmatch(graphGet(t, handler, "/").Body.String(), -1) {
		paths[m[1]] = ""
	}

	frame := graphGet(t, handler, viewerDir+"viewer.html").Body.String()
	for _, m := range refRe.FindAllStringSubmatch(frame, -1) {
		paths[viewerDir+strings.TrimPrefix(m[1], "./")] = ""
	}

	// browsers refuse to run a module that is not served as JavaScript
	paths[viewerDir+"component.mjs"] = "text/javascript"

	for _, path := range []string{"/static/brand/logo.svg", "/static/brand/wordmark.svg"} {
		if _, ok := paths[path]; !ok {
			t.Errorf("the page does not load %s", path)
		}
	}

	if len(paths) < 8 {
		t.Fatalf("found only %d viewer files to check: %v", len(paths), paths)
	}

	for path, contentType := range paths {
		rec := graphGet(t, handler, path)
		if rec.Code != http.StatusOK {
			t.Errorf("GET %s = %d, want %d", path, rec.Code, http.StatusOK)
		}

		if got := rec.Header().Get("Content-Type"); !strings.HasPrefix(got, contentType) {
			t.Errorf("GET %s has content type %q, want %q", path, got, contentType)
		}
	}

	if rec := graphGet(t, handler, viewerDir+"assets/"); rec.Code != http.StatusNotFound {
		t.Errorf("GET %sassets/ = %d, want %d", viewerDir, rec.Code, http.StatusNotFound)
	}
}

func TestGraphHandlerStaticDirNeedsTemplate(t *testing.T) {
	if _, err := graphHandler("", t.TempDir(), TopoData{}, nil); err == nil {
		t.Fatal("graphHandler() with a static dir and no template succeeded, want an error")
	}
}

func TestTopologyAnnotations(t *testing.T) {
	tests := map[string]struct {
		content *string
		want    string
	}{
		"no annotations file": {},
		"annotations": {
			content: new(`{"nodeAnnotations":[]}`),
			want:    `{"nodeAnnotations":[]}`,
		},
		"not JSON": {content: new(`{"nodeAnnotations":`)},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			c := newGraphTestCLab(t, nil)

			if tt.content != nil {
				annotationsFile := c.TopoPaths.TopologyFilenameAbsPath() + annotationsFileSuffix
				if err := os.WriteFile(annotationsFile, []byte(*tt.content), 0o644); err != nil {
					t.Fatalf("failed to write annotations file: %v", err)
				}
			}

			if got := c.TopologyAnnotations(); got != tt.want {
				t.Fatalf("TopologyAnnotations() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestGraphFilename(t *testing.T) {
	tests := map[string]string{
		"lab.clab.yml":    "lab.clab.yml",
		"lab.clab.yaml":   "lab.clab.yaml",
		"lab.clab.gotmpl": "lab.clab.yml",
	}

	for topoFile, want := range tests {
		t.Run(topoFile, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), topoFile)
			if err := os.WriteFile(path, []byte("name: graphtest\n"), 0o644); err != nil {
				t.Fatalf("failed to write temp topology file: %v", err)
			}

			tp, err := clabtypes.NewTopoPaths(path, nil)
			if err != nil {
				t.Fatalf("failed to create TopoPaths: %v", err)
			}

			if got := (&CLab{TopoPaths: tp}).GraphFilename(); got != want {
				t.Fatalf("GraphFilename() = %q, want %q", got, want)
			}
		})
	}
}
