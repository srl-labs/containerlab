// Copyright 2020 Nokia
// Licensed under the BSD 3-Clause License.
// SPDX-License-Identifier: BSD-3-Clause

package core

import (
	"context"
	"embed"
	"encoding/json"
	"fmt"
	"html/template"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"strings"
	"syscall"

	"github.com/awalterschulze/gographviz"
	"github.com/charmbracelet/log"
	"github.com/google/shlex"
	clabconstants "github.com/srl-labs/containerlab/constants"
	claberrors "github.com/srl-labs/containerlab/errors"
	clabinternalmermaid "github.com/srl-labs/containerlab/internal/mermaid"
	clabnodes "github.com/srl-labs/containerlab/nodes"
	clabruntime "github.com/srl-labs/containerlab/runtime"
	clabtypes "github.com/srl-labs/containerlab/types"
	clabutils "github.com/srl-labs/containerlab/utils"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/image"
	dockerC "github.com/docker/docker/client"
	"golang.org/x/term"
)

const (
	blue  = "blue"
	white = "white"
	red   = "red"
	green = "green"
	black = "black"
)

type GraphTopo struct {
	Nodes []clabtypes.ContainerDetails `json:"nodes,omitempty"`
	Links []Link                       `json:"links,omitempty"`
}

type Link struct {
	Source         string `json:"source,omitempty"`
	SourceEndpoint string `json:"source_endpoint,omitempty"`
	Target         string `json:"target,omitempty"`
	TargetEndpoint string `json:"target_endpoint,omitempty"`
}

// annotationsFileSuffix is appended to the name of a topology file to get the name of the file
// the containerlab apps save the layout of that topology in.
const annotationsFileSuffix = ".annotations.json"

// TopoData is the data the graph HTML template is rendered with.
type TopoData struct {
	// Name is the lab name.
	Name string
	// Data is the JSON encoded GraphTopo.
	Data template.JS
	// Topology is the topology definition as containerlab rendered it.
	Topology string
	// Annotations is the content of the annotations file found next to the topology file,
	// empty when there is none.
	Annotations string
	// Filename is the file name the topology definition is offered for download with.
	Filename string
	// StateURL is the URL the state of the deployed lab is served under, empty when the graph is
	// drawn from the topology file alone.
	StateURL string
}

// noListFs embeds the http.Dir to override the Open method of a filesystem to prevent listing of
// static files, see:
// https://github.com/srl-labs/containerlab/pull/802#discussion_r815373751
type noListFs struct {
	http.FileSystem
}

var g *gographviz.Graph

// GenerateDotGraph generates a graph of the lab topology.
func (c *CLab) GenerateDotGraph(ctx context.Context) error {
	log.FromContext(ctx).Info("Generating lab graph...")

	g = gographviz.NewGraph()
	graphName := dotIdentifier(c.TopoPaths.TopologyFilenameWithoutExt())
	if err := g.SetName(graphName); err != nil {
		return err
	}

	if err := g.SetDir(false); err != nil {
		return err
	}

	var attr map[string]string

	// Process the Nodes
	for nodeName, node := range c.Nodes {
		if isInternalNode(node) {
			continue
		}

		attr = make(map[string]string)
		attr["color"] = red
		attr["style"] = "filled"
		attr["fillcolor"] = red
		attr["label"] = nodeName
		attr["xlabel"] = node.Config().Kind

		if strings.TrimSpace(node.Config().Group) != "" {
			attr["group"] = node.Config().Group
			if strings.Contains(node.Config().Group, "bb") {
				attr["fillcolor"] = blue
				attr["color"] = blue
				attr["fontcolor"] = white
			} else if strings.Contains(node.Config().Kind, "srl") {
				attr["fillcolor"] = green
				attr["color"] = green
				attr["fontcolor"] = black
			}
		}

		if err := g.AddNode(graphName,
			node.Config().ShortName, attr); err != nil {
			return err
		}
	}

	// Process the links between Nodes
	for _, link := range c.Links {
		attr = make(map[string]string)
		attr["color"] = black

		eps := link.GetEndpoints()
		// Skip links that are not point-to-point (e.g. dummy, host, macvlan,
		// mgmt-net links expose a single endpoint). Indexing eps[1] on such
		// links would panic, so they are not rendered as edges.
		if len(eps) != 2 {
			log.FromContext(ctx).Debugf(
				"skipping non point-to-point link with %d endpoint(s) in dot graph",
				len(eps),
			)
			continue
		}
		ANodeName := eps[0].GetNode().GetShortName()
		BNodeName := eps[1].GetNode().GetShortName()

		if (strings.Contains(ANodeName, "client")) ||
			(strings.Contains(BNodeName, "client")) {
			attr["color"] = blue
		}

		if err := g.AddEdge(ANodeName, BNodeName, false, attr); err != nil {
			return err
		}
	}

	// create graph directory
	clabutils.CreateDirectory(c.TopoPaths.TopologyLabDir(), clabconstants.PermissionsDirDefault)
	clabutils.CreateDirectory(c.TopoPaths.GraphDir(), clabconstants.PermissionsDirDefault)

	// create graph filename
	dotfile := c.TopoPaths.GraphFilename(".dot")
	if err := clabutils.CreateFile(dotfile, g.String()); err != nil {
		return fmt.Errorf("failed to write dot graph file: %w", err)
	}
	log.FromContext(ctx).Infof("Created %s", dotfile)

	pngfile := c.TopoPaths.GraphFilename(".png")

	// Only try to create png
	if commandExists("dot") {
		err := generatePngFromDot(ctx, dotfile, pngfile)
		if err != nil {
			return err
		}

		log.FromContext(ctx).Info("Created ", pngfile)
	}

	return nil
}

func dotIdentifier(id string) string {
	return strconv.Quote(id)
}

// generatePngFromDot generated PNG from the provided dot file.
func generatePngFromDot(ctx context.Context, dotfile, outfile string) (err error) {
	_, err = exec.CommandContext(ctx, "dot", "-o", outfile, "-Tpng", dotfile).CombinedOutput()
	if err != nil {
		log.FromContext(ctx).Errorf(
			"failed to generate png (%v) from dot file (%v), with error (%v)",
			outfile,
			dotfile,
			err,
		)

		return fmt.Errorf(
			"failed to generate png (%v) from dot file (%v), with error (%v)",
			outfile,
			dotfile,
			err,
		)
	}

	return nil
}

// commandExists checks for the existence of the given command on the system.
func commandExists(cmd string) bool {
	_, err := exec.LookPath(cmd)
	if err == nil {
		log.Debugf("executable %s exists!", cmd)
	} else {
		log.Debugf("executable %s doesn't exist!", cmd)
	}

	return err == nil
}

// Open is a custom FS opener that prevents listing of the files in the filesystem
// see https://github.com/srl-labs/containerlab/pull/802#discussion_r815373751
func (nfs noListFs) Open(name string) (result http.File, err error) {
	f, err := nfs.FileSystem.Open(name)
	if err != nil {
		return
	}

	stat, err := f.Stat()
	if err != nil {
		return
	}

	if stat.IsDir() {
		return nil, os.ErrNotExist
	}

	return f, nil
}

func buildGraphNode(node clabnodes.Node) clabtypes.ContainerDetails {
	return clabtypes.ContainerDetails{
		Name:        node.Config().ShortName,
		Kind:        node.Config().Kind,
		Image:       node.Config().Image,
		Group:       node.Config().Group,
		State:       clabconstants.NotApplicable,
		IPv4Address: node.Config().MgmtIPv4Address,
		IPv6Address: node.Config().MgmtIPv6Address,
	}
}

func (c *CLab) BuildGraphFromTopo(g *GraphTopo) {
	log.Info("building graph from topology file")

	for _, node := range c.Nodes {
		if isInternalNode(node) {
			continue
		}
		g.Nodes = append(g.Nodes, buildGraphNode(node))
	}
}

func (c *CLab) BuildGraphFromDeployedLab(g *GraphTopo, containers []clabruntime.GenericContainer) {
	containerNames := make(map[string]struct{})

	for idx := range containers {
		log.Debugf("looking for node name %s", containers[idx].Labels[clabconstants.NodeName])

		if node, ok := c.Nodes[containers[idx].Labels[clabconstants.NodeName]]; ok {
			if isInternalNode(node) {
				continue
			}
			containerNames[node.Config().ShortName] = struct{}{}
			g.Nodes = append(g.Nodes, clabtypes.ContainerDetails{
				Name:        node.Config().ShortName,
				Kind:        node.Config().Kind,
				Image:       node.Config().Image,
				Group:       node.Config().Group,
				State:       fmt.Sprintf("%s/%s", containers[idx].State, containers[idx].Status),
				IPv4Address: containers[idx].GetContainerIPv4(),
				IPv6Address: containers[idx].GetContainerIPv6(),
			})
		}
	}

	for _, node := range c.Nodes {
		if isInternalNode(node) {
			continue
		}
		if _, exist := containerNames[node.Config().ShortName]; !exist {
			g.Nodes = append(g.Nodes, buildGraphNode(node))
		}
	}
}

func (c *CLab) GenerateMermaidGraph(direction string) error {
	fc := clabinternalmermaid.NewFlowChart()

	fc.SetTitle(c.Config.Name)

	if err := fc.SetDirection(direction); err != nil {
		return err
	}

	// Process the links between Nodes
	for _, link := range c.Links {
		eps := link.GetEndpoints()
		// Skip links that are not point-to-point (e.g. dummy, host, macvlan,
		// mgmt-net links expose a single endpoint). Indexing eps[1] on such
		// links would panic, so they are not rendered as edges.
		if len(eps) != 2 {
			log.Debugf(
				"skipping non point-to-point link with %d endpoint(s) in mermaid graph",
				len(eps),
			)
			continue
		}
		fc.AddEdge(eps[0].GetNode().GetShortName(), eps[1].GetNode().GetShortName())
	}

	// create graph directory
	clabutils.CreateDirectory(c.TopoPaths.TopologyLabDir(), clabconstants.PermissionsDirDefault)
	clabutils.CreateDirectory(c.TopoPaths.GraphDir(), clabconstants.PermissionsDirDefault)

	// create graph filename
	fname := c.TopoPaths.GraphFilename(".mermaid")

	// Generate graph
	var w strings.Builder
	fc.Generate(&w)
	if err := clabutils.CreateFile(fname, w.String()); err != nil {
		return fmt.Errorf("failed to write mermaid graph file: %w", err)
	}

	log.Infof("Created mermaid diagram file: %s", fname)

	return nil
}

// RenderedTopology returns the topology definition with its template executed and the
// environment variables expanded.
func (c *CLab) RenderedTopology() string {
	return string(c.renderedTopology)
}

// TopologyAnnotations returns the content of the annotations file the containerlab apps save
// next to the topology file, or an empty string when there is no usable one.
func (c *CLab) TopologyAnnotations() string {
	annotationsFile := c.TopoPaths.TopologyFilenameAbsPath() + annotationsFileSuffix

	b, err := os.ReadFile(annotationsFile)
	if err != nil {
		log.Debugf("not using topology annotations: %v", err)

		return ""
	}

	if !json.Valid(b) {
		log.Warnf("Ignoring topology annotations in %s: not a valid JSON document", annotationsFile)

		return ""
	}

	return string(b)
}

// GraphFilename returns the file name the rendered topology is offered for download with.
func (c *CLab) GraphFilename() string {
	// a rendered topology template is not a template anymore
	if c.TopoPaths.TopologyFileExt() == ".gotmpl" {
		return c.TopoPaths.TopologyFilenameWithoutExt() + ".yml"
	}

	return c.TopoPaths.TopologyFilenameBase()
}

//go:embed graph_templates/viewer/index.html
var defaultTemplate string

//go:embed all:graph_templates/viewer/static
var defaultStatic embed.FS

// graphHandler returns the handler serving the topology graph page, its static files and the
// state of the lab. Without a state function the lab is served as not deployed.
func graphHandler(
	tmpl, staticDir string,
	topoD TopoData,
	state graphStateFunc,
) (http.Handler, error) {
	var t *template.Template

	switch {
	case tmpl == "":
		t = template.Must(template.New("index.html").Parse(defaultTemplate))
	case clabutils.FileExists(tmpl):
		t = template.Must(template.ParseFiles(tmpl))
	default:
		return nil, fmt.Errorf("%w. Path %s", claberrors.ErrFileNotFound, tmpl)
	}

	if staticDir != "" && tmpl == "" {
		return nil, fmt.Errorf("the --static-dir flag must be used with the --template flag")
	}

	var staticFS http.FileSystem

	if staticDir == "" {
		// extract the sub fs with static files from the embedded fs
		subFS, err := fs.Sub(defaultStatic, "graph_templates/viewer/static")
		if err != nil {
			return nil, err
		}

		staticFS = http.FS(subFS)
	} else {
		log.Infof("Serving static files from directory: %s", staticDir)

		staticFS = http.Dir(staticDir)
	}

	if state != nil {
		topoD.StateURL = graphStatePath
	}

	mux := http.NewServeMux()

	svr := http.FileServer(noListFs{staticFS})
	mux.Handle("/static/", http.StripPrefix("/static/", svr))
	mux.Handle(graphStatePath, &graphStateHandler{read: state})

	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		_ = t.Execute(w, topoD)
	})

	return mux, nil
}

// ServeTopoGraph serves the topology graph page. Unless offline is set, the page is given the
// state of the deployed lab as well, read anew while the page is open.
func (c *CLab) ServeTopoGraph(tmpl, staticDir, srv string, topoD TopoData, offline bool) error {
	var state graphStateFunc
	if !offline {
		state = c.GraphState
	}

	handler, err := graphHandler(tmpl, staticDir, topoD, state)
	if err != nil {
		return err
	}

	// If the server binds to 0.0.0.0, show all routable addresses for better usability
	if strings.HasPrefix(srv, "0.0.0.0:") {
		port := strings.Split(srv, ":")[1]

		routableAddrs, err := clabutils.GetRoutableAddresses()
		if err != nil {
			log.Debugf("Failed to get routable addresses: %v", err)
			log.Infof("Serving topology graph on http://%s", srv)
		} else if len(routableAddrs) > 0 {
			sb := strings.Builder{}
			for _, addr := range routableAddrs {
				// Format IPv6 addresses properly
				if strings.Contains(addr, ":") {
					sb.WriteString(fmt.Sprintf("  http://[%s]:%s\n", addr, port))
				} else {
					sb.WriteString(fmt.Sprintf("  http://%s:%s\n", addr, port))
				}
			}

			log.Info("Serving topology graph", "addresses", sb.String())
		}
	} else {
		log.Info("Serving topology graph", "address", srv)
	}

	return http.ListenAndServe(srv, handler)
}

// GenerateDrawioDiagram pulls (if needed) and runs the "clab-io-draw" container in interactive
// TTY mode. The container is removed automatically when the TUI session ends.
func (c *CLab) GenerateDrawioDiagram(version string, userArgs []string) error { //nolint: funlen
	client, err := dockerC.NewClientWithOpts(dockerC.FromEnv, dockerC.WithAPIVersionNegotiation())
	if err != nil {
		log.Errorf("Failed to create Docker client: %v", err)

		return fmt.Errorf("failed to create Docker client: %w", err)
	}

	ctx := context.Background()
	imageName := fmt.Sprintf("ghcr.io/srl-labs/clab-io-draw:%s", version)

	// If user asks for "latest" => always pull. Otherwise only if missing.
	if version == "latest" {
		log.Infof("Forcing a pull of the latest image: %s", imageName)

		if err := forcePull(ctx, client, imageName); err != nil {
			return fmt.Errorf("failed to pull latest image: %w", err)
		}
	} else {
		if err := pullImageIfNotPresent(ctx, client, imageName); err != nil {
			return fmt.Errorf("could not ensure image presence: %w", err)
		}
	}

	topoFile := c.TopoPaths.TopologyFilenameBase()

	// Turn user-supplied arguments into properly tokenized slice
	parsedArgs := parseDrawioArgs(userArgs)
	cmdArgs := append([]string{"-i", topoFile}, parsedArgs...)

	log.Infof("Launching clab-io-draw version=%s with arguments: %v", version, cmdArgs)

	// Create the container in TTY mode with an open STDIN
	createResp, err := client.ContainerCreate(
		ctx,
		&container.Config{
			Image:     imageName,
			Cmd:       cmdArgs,
			Tty:       true,
			OpenStdin: true,
			Env: []string{
				"TERM=xterm-256color",
				"COLORTERM=truecolor", // 4-bit color support
			},
		},
		&container.HostConfig{
			Binds: []string{
				drawioBindMount(c.TopoPaths.TopologyFileDir(), c.globalRuntimeName),
			},
		},
		nil,
		nil,
		"",
	)
	if err != nil {
		log.Errorf("Failed to create container for clab-io-draw: %v", err)
		return fmt.Errorf("failed to create container: %w", err)
	}

	containerID := createResp.ID

	// Attach to TTY
	attachResp, err := client.ContainerAttach(ctx, containerID, container.AttachOptions{
		Stream: true,
		Stdin:  true,
		Stdout: true,
		Stderr: true,
	})
	if err != nil {
		log.Errorf("Failed to attach to container: %v", err)
		return fmt.Errorf("failed to attach to container: %w", err)
	}

	defer attachResp.Close()

	// Start the container
	if err := client.ContainerStart(ctx, containerID, container.StartOptions{}); err != nil {
		log.Errorf("Failed to start container: %v", err)
		return fmt.Errorf("failed to start container: %w", err)
	}

	// If we're running in a real terminal, set raw mode & handle resizing
	inTerminal := term.IsTerminal(int(os.Stdin.Fd()))

	var oldState *term.State

	if inTerminal {
		oldState, err = term.MakeRaw(int(os.Stdin.Fd()))
		if err != nil {
			log.Warnf("Unable to set terminal to raw mode: %v", err)
		}
	}

	sigCh := make(chan os.Signal, 1)

	signal.Notify(sigCh, syscall.SIGWINCH, syscall.SIGINT, syscall.SIGTERM)

	go func() {
		for s := range sigCh {
			switch s {
			case syscall.SIGWINCH:
				if inTerminal {
					resizeDockerTTY(ctx, client, containerID)
				}
			case syscall.SIGINT, syscall.SIGTERM:
				log.Infof("Received signal %v, stopping container %s", s, containerID)

				timeoutSec := 2

				_ = client.ContainerStop(ctx, containerID,
					container.StopOptions{Timeout: &[]int{timeoutSec}[0]})
			}
		}
	}()

	if inTerminal {
		resizeDockerTTY(ctx, client, containerID)
	}

	// Pipe local -> container
	go func() { _, _ = io.Copy(attachResp.Conn, os.Stdin) }()

	// Pipe container -> local
	errChan := make(chan error, 1)

	go func() {
		_, copyErr := io.Copy(os.Stdout, attachResp.Reader)
		errChan <- copyErr
	}()

	// Wait for container to exit
	waitCh, waitErrCh := client.ContainerWait(ctx, containerID, container.WaitConditionNotRunning)

	var exitCode int64

	select {
	case we := <-waitErrCh:
		if we != nil {
			log.Errorf("Error waiting for container: %v", we)
			return fmt.Errorf("error waiting for container: %w", we)
		}
	case status := <-waitCh:
		if status.Error != nil {
			log.Errorf("Container wait error: %s", status.Error.Message)
			return fmt.Errorf("container wait error: %s", status.Error.Message)
		}

		exitCode = status.StatusCode
	}

	// If copying container output ended in an error, log it
	if cErr := <-errChan; cErr != nil && cErr != io.EOF {
		log.Warnf("Error reading container output: %v", cErr)
	}

	// Restore terminal state if needed
	if oldState != nil {
		_ = term.Restore(int(os.Stdin.Fd()), oldState)
	}

	// Remove container
	removeOpts := container.RemoveOptions{Force: true}
	if err := client.ContainerRemove(ctx, containerID, removeOpts); err != nil {
		log.Warnf("Failed to remove container %s: %v", containerID, err)
	}

	if exitCode != 0 {
		return fmt.Errorf("clab-io-draw container exited with code %d", exitCode)
	}

	log.Info("Diagram created successfully.")

	return nil
}

// forcePull always does a Docker Pull, even if the image is already present locally.
func forcePull(ctx context.Context, client *dockerC.Client, imageName string) error {
	log.FromContext(ctx).Infof("Pulling image %q forcibly", imageName)

	rc, err := client.ImagePull(ctx, imageName, image.PullOptions{})
	if err != nil {
		return fmt.Errorf("failed to pull image %q: %w", imageName, err)
	}

	defer rc.Close()

	// Must consume entire body or Docker won't finalize the pull
	_, _ = io.Copy(io.Discard, rc)

	return nil
}

// pullImageIfNotPresent does an Inspect first. If not found, does a pull.
// If found, just logs that it's skipping.
func pullImageIfNotPresent(ctx context.Context, client *dockerC.Client, imageName string) error {
	_, _, err := client.ImageInspectWithRaw(ctx, imageName)
	if err == nil {
		// Found locally
		log.FromContext(ctx).Debugf("Image %q already present locally; skipping pull", imageName)

		return nil
	}

	if dockerC.IsErrNotFound(err) {
		log.FromContext(ctx).Infof("Image %q not found locally; pulling...", imageName)

		rc, pErr := client.ImagePull(ctx, imageName, image.PullOptions{})
		if pErr != nil {
			return fmt.Errorf("failed to pull image %q: %w", imageName, pErr)
		}

		defer rc.Close()

		_, _ = io.Copy(io.Discard, rc)

		return nil
	}

	return fmt.Errorf("failed to inspect image %q: %w", imageName, err)
}

// resizeDockerTTY attempts to match the container's TTY size to the local terminal size.
// Called on startup and whenever SIGWINCH is received.
func resizeDockerTTY(ctx context.Context, client *dockerC.Client, containerID string) {
	w, h, err := term.GetSize(int(os.Stdin.Fd()))
	if err != nil {
		log.FromContext(ctx).Debugf("Unable to get local terminal size: %v", err)

		return
	}

	if resizeErr := client.ContainerResize(ctx, containerID, container.ResizeOptions{
		Width:  uint(w),
		Height: uint(h),
	}); resizeErr != nil {
		log.FromContext(ctx).Debugf("Failed to resize container TTY: %v", resizeErr)
	}
}

func drawioBindMount(topologyDir, runtimeName string) string {
	bind := fmt.Sprintf("%s:/data", topologyDir)
	if runtimeName == "podman" {
		bind += ":z"
	}

	return bind
}

func parseDrawioArgs(argList []string) []string {
	// If the user passes multiple tokens in one argument, e.g. "-I --theme nokia_modern",
	// we'll parse them into separate tokens.
	var finalTokens []string

	for _, rawArg := range argList {
		parsed, err := shlex.Split(rawArg)
		if err != nil {
			// If splitting fails, fallback to using the entire rawArg
			log.Warnf("Failed to parse %q via shlex; using as a single token", rawArg)
			finalTokens = append(finalTokens, rawArg)
		} else {
			finalTokens = append(finalTokens, parsed...)
		}
	}

	return finalTokens
}
