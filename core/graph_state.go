// Copyright 2020 Nokia
// Licensed under the BSD 3-Clause License.
// SPDX-License-Identifier: BSD-3-Clause

package core

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"sort"
	"sync"
	"time"

	"github.com/charmbracelet/log"
	clabconstants "github.com/srl-labs/containerlab/constants"
	clabruntime "github.com/srl-labs/containerlab/runtime"
	clabtypes "github.com/srl-labs/containerlab/types"
)

const (
	// graphStatePath is the path the graph web server serves the state of the lab under.
	graphStatePath = "/state"

	// graphStateMaxAge is how long a lab state is served before it is read again.
	graphStateMaxAge = 2 * time.Second

	// graphStateTimeout is how long reading the lab state may take. The topology viewer gives
	// up on a request after the same time.
	graphStateTimeout = 10 * time.Second

	containerStateRunning = "running"
)

// GraphState is the state of a deployed lab, in the form the topology viewer reads it.
type GraphState struct {
	Nodes []GraphStateNode `json:"nodes"`
}

// GraphStateNode is the state of a container of the lab.
type GraphStateNode struct {
	// Name is the name of the node in the topology. A component of a distributed node is
	// named <node>-<slot>.
	Name string `json:"name"`
	// State is the container state, such as running or exited.
	State string `json:"state"`
	// Status is the status line of the container, such as "Up 5 minutes (healthy)".
	Status      string `json:"status,omitempty"`
	IPv4Address string `json:"ipv4Address,omitempty"`
	IPv6Address string `json:"ipv6Address,omitempty"`
	// Interfaces are the interfaces of a running container that the links of the topology end
	// on.
	Interfaces []GraphStateInterface `json:"interfaces,omitempty"`
}

// GraphStateInterface is the state of an interface of a node.
type GraphStateInterface struct {
	Name  string `json:"name"`
	Alias string `json:"alias,omitempty"`
	// State is the operational state, such as up or down.
	State string `json:"state"`
}

// GraphState returns the state of the deployed lab: its containers with their management
// addresses and, when running as root, the interfaces their links end on. It returns nil when
// no containers of the lab are found.
func (c *CLab) GraphState(ctx context.Context) (*GraphState, error) {
	containers, err := c.ListContainers(ctx, WithListLabName(c.Config.Name))
	if err != nil {
		return nil, err
	}

	if len(containers) == 0 {
		return nil, nil
	}

	endpoints := c.graphStateEndpoints()
	nodes, listed := c.labeledGraphStateNodes(ctx, containers, endpoints)

	// containers that containerlab did not create (ie. ext-container) have no lab labels
	for name, node := range c.Nodes {
		if _, ok := listed[name]; ok || isInternalNode(node) {
			continue
		}

		nodeContainers, err := node.GetContainers(ctx)
		if err != nil {
			continue
		}

		for idx := range nodeContainers {
			ctr := &nodeContainers[idx]
			nodes = append(nodes, c.graphStateNode(ctx, name, ctr, ctr, endpoints[name]))
		}
	}

	sort.SliceStable(nodes, func(i, j int) bool {
		return nodes[i].Name < nodes[j].Name
	})

	return &GraphState{Nodes: nodes}, nil
}

// graphStateEndpoints returns the interfaces the links of the topology end on, by node. An
// interface is listed under its name and its alias.
func (c *CLab) graphStateEndpoints() map[string]map[string]struct{} {
	endpoints := make(map[string]map[string]struct{})

	for _, link := range c.Links {
		for _, ep := range link.GetEndpoints() {
			node := ep.GetNode().GetShortName()
			if endpoints[node] == nil {
				endpoints[node] = make(map[string]struct{})
			}

			for _, name := range []string{ep.GetIfaceName(), ep.GetIfaceAlias()} {
				if name != "" {
					endpoints[node][name] = struct{}{}
				}
			}
		}
	}

	return endpoints
}

// labeledGraphStateNodes returns the state of the containers that carry the labels of a lab
// node, and the names of the topology nodes these containers belong to.
func (c *CLab) labeledGraphStateNodes(
	ctx context.Context,
	containers []clabruntime.GenericContainer,
	endpoints map[string]map[string]struct{},
) (nodes []GraphStateNode, listed map[string]struct{}) {
	// A node may leave its network namespace to an internal container. That container has the
	// management addresses of the node, and of each of its components.
	holders := make(map[string]*clabruntime.GenericContainer)

	for idx := range containers {
		if containers[idx].Labels[clabconstants.InternalNode] == "true" {
			holders[containers[idx].Labels[clabconstants.RootNodeName]] = &containers[idx]
		}
	}

	nodes = make([]GraphStateNode, 0, len(containers))
	listed = make(map[string]struct{}, len(containers))

	for idx := range containers {
		ctr := &containers[idx]
		name := ctr.Labels[clabconstants.NodeName]

		if name == "" || ctr.Labels[clabconstants.ToolType] != "" ||
			ctr.Labels[clabconstants.InternalNode] == "true" {
			continue
		}

		// a component of a distributed node is labeled with the node it is a part of
		root := ctr.Labels[clabconstants.RootNodeName]
		if root == "" {
			root = name
		}

		listed[root] = struct{}{}

		addressed := ctr
		if holder, ok := holders[root]; ok {
			addressed = holder
		}

		nodes = append(nodes, c.graphStateNode(ctx, name, ctr, addressed, endpoints[root]))
	}

	return nodes, listed
}

// graphStateNode returns the state of the container of a node. The management addresses are
// taken from addressed, the container that holds the network namespace of the node. Of its
// interfaces only those in endpoints are listed.
func (c *CLab) graphStateNode(
	ctx context.Context,
	name string,
	ctr, addressed *clabruntime.GenericContainer,
	endpoints map[string]struct{},
) GraphStateNode {
	node := GraphStateNode{
		Name:        name,
		State:       ctr.State,
		Status:      ctr.Status,
		IPv4Address: addressed.NetworkSettings.IPv4addr,
		IPv6Address: addressed.NetworkSettings.IPv6addr,
	}

	// Only a running container has a network namespace to look into, which takes root
	// privileges. A host node is not a container and has no runtime.
	if len(endpoints) == 0 || ctr.Runtime == nil || ctr.State != containerStateRunning ||
		os.Geteuid() != 0 {
		return node
	}

	// the state is read every few seconds, a failure is not worth more than a debug message
	interfaces, err := c.ListContainerInterfaces(ctx, ctr)
	if err != nil {
		log.Debugf("no interface state for node %s: %v", name, err)

		return node
	}

	node.Interfaces = graphStateInterfaces(interfaces.Interfaces, endpoints)

	return node
}

// graphStateInterfaces returns the state of the interfaces that are in endpoints by their
// name or their alias. A network namespace has more interfaces than the links of the lab end
// on, and that of a node in the host network mode has those of the host: they are left out.
func graphStateInterfaces(
	interfaces []*clabtypes.ContainerInterfaceDetails,
	endpoints map[string]struct{},
) []GraphStateInterface {
	var state []GraphStateInterface

	for _, iface := range interfaces {
		_, named := endpoints[iface.InterfaceName]
		_, aliased := endpoints[iface.InterfaceAlias]

		if !named && !aliased {
			continue
		}

		state = append(state, GraphStateInterface{
			Name:  iface.InterfaceName,
			Alias: iface.InterfaceAlias,
			State: iface.InterfaceState,
		})
	}

	sort.Slice(state, func(i, j int) bool {
		return state[i].Name < state[j].Name
	})

	return state
}

// graphStateFunc returns the state of the deployed lab, nil for a lab that is not deployed.
type graphStateFunc func(ctx context.Context) (*GraphState, error)

// graphStateHandler serves the state of the lab as JSON, and null for a lab that is not
// deployed. The topology viewer asks for the state every few seconds, and so does every other
// open page: a state is read once for all of them and served for graphStateMaxAge.
type graphStateHandler struct {
	// read is nil when the graph is drawn from the topology file alone.
	read graphStateFunc

	mu sync.Mutex
	// body is the last state read, nil when there is none or the last read failed.
	body   []byte
	readAt time.Time
	// reading is closed when the read under way ends, nil when there is none.
	reading chan struct{}
	failed  bool
}

func (h *graphStateHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, err := h.state(r.Context())
	if err != nil {
		http.Error(w, "failed to read the state of the lab", http.StatusInternalServerError)

		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(body)
}

// state returns the JSON encoded state of the lab. A state that is too old is read anew by one
// request. The requests that come in the meantime are served the state there is, and wait for
// the read only when there is none.
func (h *graphStateHandler) state(ctx context.Context) ([]byte, error) {
	if h.read == nil {
		return []byte("null"), nil
	}

	for {
		h.mu.Lock()

		if h.body != nil && (h.reading != nil || time.Since(h.readAt) < graphStateMaxAge) {
			body := h.body
			h.mu.Unlock()

			return body, nil
		}

		if h.reading == nil {
			reading := make(chan struct{})
			h.reading = reading
			h.mu.Unlock()

			return h.refresh(ctx, reading)
		}

		reading := h.reading
		h.mu.Unlock()

		select {
		case <-reading:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

// refresh reads the state of the lab and keeps it for the requests to come. It ends the read
// that reading stands for.
func (h *graphStateHandler) refresh(ctx context.Context, reading chan struct{}) ([]byte, error) {
	var (
		body []byte
		err  error
	)

	defer func() {
		h.mu.Lock()
		defer h.mu.Unlock()

		h.reading = nil
		close(reading)

		if body == nil {
			// a state that cannot be read fails on every request, one warning is enough
			if !h.failed && err != nil && ctx.Err() == nil {
				log.Warn("Failed to read the state of the lab", "err", err)

				h.failed = true
			}

			h.body = nil

			return
		}

		h.body, h.readAt, h.failed = body, time.Now(), false
	}()

	readCtx, cancel := context.WithTimeout(ctx, graphStateTimeout)
	defer cancel()

	state, err := h.read(readCtx)
	if err != nil {
		return nil, err
	}

	body, err = json.Marshal(state)

	return body, err
}
