// Copyright 2020 Nokia
// Licensed under the BSD 3-Clause License.
// SPDX-License-Identifier: BSD-3-Clause

package cmd

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/charmbracelet/log"
	tableWriter "github.com/jedib0t/go-pretty/v6/table"
	"github.com/jedib0t/go-pretty/v6/text"
	"github.com/spf13/cobra"
	clabconstants "github.com/srl-labs/containerlab/constants"
	clabcore "github.com/srl-labs/containerlab/core"
	clabruntime "github.com/srl-labs/containerlab/runtime"
	clabtypes "github.com/srl-labs/containerlab/types"
	clabutils "github.com/srl-labs/containerlab/utils"
)

func inspectCmd(o *Options) (*cobra.Command, error) {
	c := &cobra.Command{
		Use:   "inspect",
		Short: "inspect lab details",
		Long: "show details about a particular lab or all running labs\n" +
			"reference: https://containerlab.dev/cmd/inspect/",
		Aliases: []string{"ins", "i"},
		RunE: func(cobraCmd *cobra.Command, _ []string) error {
			return inspectFn(cobraCmd, o)
		},
	}

	c.Flags().BoolVarP(
		&o.Inspect.Details,
		"details",
		"", o.Inspect.Details,
		"print all details of lab containers (JSON format, grouped by lab)",
	)
	c.Flags().StringVarP(
		&o.Inspect.Format,
		"format",
		"f",
		o.Inspect.Format,
		"output format. One of [table, json, csv]",
	)
	c.Flags().BoolVarP(
		&o.Destroy.All,
		"all",
		"a",
		o.Destroy.All,
		"show all deployed containerlab labs",
	)
	c.Flags().BoolVarP(
		&o.Inspect.Wide,
		"wide",
		"w",
		o.Inspect.Wide,
		"also more details about a lab and its nodes",
	)
	c.Flags().BoolVarP(
		&o.Inspect.Containers,
		"containers",
		"", o.Inspect.Containers,
		"show every container of a lab, including node components and internal helper containers",
	)

	interfacesC := &cobra.Command{
		Use:   "interfaces",
		Short: "inspect interfaces of one or multiple nodes in a lab",
		Long: "show interfaces and their attributes in a specific deployed lab\n" +
			"reference: https://containerlab.dev/cmd/inspect/interfaces/",
		Aliases: []string{"int", "intf"},
		PreRunE: func(_ *cobra.Command, _ []string) error {
			if commandSkipsRoot(o.Global.Runtime) {
				return nil
			}

			return clabutils.CheckAndGetRootPrivs()
		},
		RunE: func(cobraCmd *cobra.Command, _ []string) error {
			return inspectInterfacesFn(cobraCmd, o)
		},
	}

	c.AddCommand(interfacesC)

	interfacesC.Flags().StringVarP(
		&o.Inspect.InterfacesFormat,
		"format",
		"f",
		o.Inspect.InterfacesFormat, "output format. One of [table, json]",
	)
	interfacesC.Flags().StringVarP(
		&o.Inspect.InterfacesNode,
		"node",
		"n",
		o.Inspect.InterfacesNode,
		"node to inspect",
	)

	return c, nil
}

func inspectFn(cobraCmd *cobra.Command, o *Options) error {
	if o.Global.TopologyName == "" && o.Global.TopologyFile == "" && !o.Destroy.All {
		return fmt.Errorf(
			"provide either a lab name (--name) or a topology file path (--topo) or the --all flag",
		)
	}

	// Format validation (only relevant if --details is NOT used)
	if !o.Inspect.Details &&
		o.Inspect.Format != clabconstants.FormatTable &&
		o.Inspect.Format != clabconstants.FormatJSON &&
		o.Inspect.Format != clabconstants.FormatCSV {
		return fmt.Errorf(
			"output format %q is not supported when --details is not used, use "+
				"'table', 'json' or 'csv'",
			o.Inspect.Format,
		)
	}
	// If --details is used, the format is implicitly JSON.
	if o.Inspect.Details {
		o.Inspect.Format = clabconstants.FormatJSON // Force JSON format if details are requested
	}

	c, err := clabcore.NewContainerLab(o.ToClabOptions()...)
	if err != nil {
		return err
	}

	containers, err := listContainers(cobraCmd.Context(), c, o)
	if err != nil {
		return err
	}

	// Handle empty results
	if len(containers) == 0 {
		switch o.Inspect.Format {
		case clabconstants.FormatJSON:
			fmt.Println("{}")
		case clabconstants.FormatCSV:
			fmt.Println(csvHeader(o))
		default: // Table format
			log.Info("no containers found")
		}

		return err
	}

	// Handle --details (always produces grouped JSON output)
	if o.Inspect.Details {
		return printContainerDetailsJSON(containers)
	}

	// Handle non-details cases (table or grouped JSON summary)
	err = PrintContainerInspect(containers, o)

	return err
}

// listContainers handles listing containers based on different criteria (topology or labels).
func listContainers(
	ctx context.Context,
	c *clabcore.CLab,
	o *Options,
) ([]clabruntime.GenericContainer, error) {
	if c.LabRuntime != nil {
		return c.ListLabRuntimeContainers(ctx, o.Destroy.All)
	}

	var listOptions []clabcore.ListOption

	switch {
	case o.Global.TopologyFile != "":
		listOptions = append(listOptions, clabcore.WithListLabName(c.Config.Name))
	case o.Global.TopologyName != "":
		listOptions = append(listOptions, clabcore.WithListLabName(o.Global.TopologyName))
	default:
		listOptions = append(listOptions, clabcore.WithListclabLabelExists())
	}

	containers, err := c.ListContainers(ctx, listOptions...)
	if err != nil {
		return nil, fmt.Errorf("failed to list containers based on labels: %s", err)
	}

	if o.Global.TopologyFile != "" {
		containers = slices.DeleteFunc(containers, func(ctr clabruntime.GenericContainer) bool {
			_, isNode := c.Nodes[ctr.Labels[clabconstants.NodeName]]
			_, isComponent := c.Nodes[ctr.Labels[clabconstants.RootNodeName]]

			return !isNode && !isComponent
		})

		// containers that containerlab did not create (ie. ext-container) have no lab labels.
		nodeContainers, err := c.ListNodesContainersIgnoreNotFound(ctx)
		if err != nil {
			return nil, fmt.Errorf("failed to list containers based on topology: %s", err)
		}

		for idx := range nodeContainers {
			if !slices.ContainsFunc(containers, func(ctr clabruntime.GenericContainer) bool {
				return ctr.ID == nodeContainers[idx].ID
			}) {
				containers = append(containers, nodeContainers[idx])
			}
		}
	}

	resolveNetworkModes(containers)

	// --details always describes every container of a lab.
	if o.Inspect.Containers || o.Inspect.Details {
		return containers, nil
	}

	return logicalNodeContainers(containers), nil
}

// logicalNodeContainers returns a single logical topology node.
func logicalNodeContainers(
	containers []clabruntime.GenericContainer,
) []clabruntime.GenericContainer {
	// Node names are unique only within a lab.
	type nodeKey struct{ lab, node string }

	holders := make(map[nodeKey]*clabruntime.GenericContainer)
	hasCPMA := make(map[nodeKey]bool)

	for idx := range containers {
		l := containers[idx].Labels
		key := nodeKey{l[clabconstants.Containerlab], l[clabconstants.RootNodeName]}

		switch {
		case key.node == "":
		case l[clabconstants.InternalNode] == "true":
			holders[key] = &containers[idx]
		case l[clabconstants.NodeName] == key.node+"-a":
			hasCPMA[key] = true
		}
	}

	result := make([]clabruntime.GenericContainer, 0, len(containers))

	for idx := range containers {
		ctr := containers[idx]
		name := ctr.Labels[clabconstants.NodeName]
		key := nodeKey{
			ctr.Labels[clabconstants.Containerlab],
			ctr.Labels[clabconstants.RootNodeName],
		}

		// Components are named <root node>-<lowercase slot>.
		isCPM := name == key.node+"-a" || (name == key.node+"-b" && !hasCPMA[key])
		if ctr.Labels[clabconstants.ToolType] != "" ||
			ctr.Labels[clabconstants.InternalNode] == "true" || (key.node != "" && !isCPM) {
			continue
		}

		if key.node == "" {
			key.node = name
		}

		if holder := holders[key]; holder != nil {
			ctr.NetworkName = holder.NetworkName
			ctr.NetworkSettings = holder.NetworkSettings
			ctr.Ports = holder.Ports
		}

		result = append(result, ctr)
	}

	return result
}

func toTableData(contDetails []clabtypes.ContainerDetails, o *Options) []tableWriter.Row {
	tabData := make([]tableWriter.Row, 0, len(contDetails))

	for i := range contDetails {
		d := &contDetails[i]
		tabRow := tableWriter.Row{}

		if o.Destroy.All {
			tabRow = append(tabRow, d.LabPath, d.LabName)
		}

		if o.Inspect.Wide {
			tabRow = append(tabRow, d.Owner)
		}

		// we do not want to print status other than health in the table view
		if !strings.Contains(d.Status, "health") {
			d.Status = ""
		} else {
			d.Status = fmt.Sprintf("(%s)", d.Status)
		}

		// Common fields
		if o.Inspect.Wide {
			// Print all fields on one line, no newlines
			tabRow = append(tabRow,
				d.Name,
				fmt.Sprintf("%s %s", d.Kind, d.Image),
				fmt.Sprintf("%s %s", d.State, d.Status),
				fmt.Sprintf("%s %s",
					ipWithoutPrefix(d.IPv4Address),
					ipWithoutPrefix(d.IPv6Address)))
		} else {
			tabRow = append(tabRow,
				d.Name,
				fmt.Sprintf("%s\n%s", d.Kind, d.Image),
				fmt.Sprintf("%s\n%s", d.State, d.Status),
				fmt.Sprintf("%s\n%s",
					ipWithoutPrefix(d.IPv4Address),
					ipWithoutPrefix(d.IPv6Address)))
		}

		if o.Inspect.Wide {
			tabRow = append(tabRow, netnsCell(d))
		}

		tabData = append(tabData, tabRow)
	}

	return tabData
}

// getShortestTopologyPath calculates the relative path to the provided topology file from
// the current working directory and returns it if it is shorted than the absolute path p.
func getShortestTopologyPath(p string) (string, error) {
	if p == "" {
		return "", nil
	}
	if strings.Contains(p, "://") {
		return p, nil
	}

	// get topo file path relative of the cwd
	cwd, err := os.Getwd()
	if err != nil {
		return "", err
	}

	relPath, err := filepath.Rel(cwd, p)
	if err != nil {
		return "", err
	}

	if len(relPath) < len(p) {
		return relPath, nil
	}

	return p, nil
}

// printContainerDetailsJSON handles the detailed JSON output of containers grouped by lab name.
func printContainerDetailsJSON(containers []clabruntime.GenericContainer) error {
	groupedDetails := make(map[string][]clabruntime.GenericContainer)
	// Sort containers first by lab name, then by container name for consistent output
	sort.Slice(containers, func(i, j int) bool {
		labNameI := containers[i].Labels[clabconstants.Containerlab]
		labNameJ := containers[j].Labels[clabconstants.Containerlab]

		if labNameI == labNameJ {
			// Use the first name if available
			nameI := ""
			if len(containers[i].Names) > 0 {
				nameI = containers[i].Names[0]
			}

			nameJ := ""
			if len(containers[j].Names) > 0 {
				nameJ = containers[j].Names[0]
			}

			return nameI < nameJ
		}

		return labNameI < labNameJ
	})

	// Group the sorted containers
	for idx := range containers {
		labName := containers[idx].Labels[clabconstants.Containerlab]
		// Ensure labName exists, default to a placeholder if missing
		// (shouldn't happen with filters)
		if labName == "" {
			labName = "_unknown_lab_"
		}

		groupedDetails[labName] = append(groupedDetails[labName], containers[idx])
	}

	b, err := json.MarshalIndent(groupedDetails, "", "  ")
	if err != nil {
		return fmt.Errorf("failed to marshal grouped container details: %v", err)
	}

	fmt.Println(string(b))

	return nil
}

func printContainerInspectJSON(contDetails []clabtypes.ContainerDetails) error {
	// Group summary results by LabName
	// Use a map where keys are lab names and values are slices of container details
	groupedLabs := make(map[string][]clabtypes.ContainerDetails)

	for idx := range contDetails {
		labName := contDetails[idx].LabName
		if labName == "" {
			labName = "_unknown_lab_" // Should not happen if filters work correctly
		}
		// Assign the *entire* ContainerDetails struct (including AbsLabPath)
		groupedLabs[labName] = append(groupedLabs[labName], contDetails[idx])
	}

	b, err := json.MarshalIndent(groupedLabs, "", "  ")
	if err != nil {
		return fmt.Errorf("failed to marshal grouped container summary: %v", err)
	}

	fmt.Println(string(b))

	return nil
}

func printContainerInspectTable(contDetails []clabtypes.ContainerDetails, o *Options) {
	// Generate and render table using the summary data (which uses relative LabPath)
	tabData := toTableData(contDetails, o)
	table := tableWriter.NewWriter()
	table.SetOutputMirror(os.Stdout)
	table.SetStyle(tableWriter.StyleRounded)
	table.Style().Format.Header = text.FormatTitle
	table.Style().Format.HeaderAlign = text.AlignCenter
	table.Style().Options.SeparateRows = true
	table.Style().Color = tableWriter.ColorOptions{
		Header: text.Colors{text.Bold},
	}

	headerBase := tableWriter.Row{"Name", "Kind/Image", "State", "IPv4/6 Address"}
	if o.Inspect.Wide {
		headerBase = slices.Insert(headerBase, 0, "Owner")
	}

	if o.Inspect.Wide {
		headerBase = append(headerBase, "Netns")
	}

	var header tableWriter.Row

	var colConfigs []tableWriter.ColumnConfig

	// Lab-level columns (Topology, Lab Name, Owner) AutoMerge across nodes of the same lab.
	if o.Destroy.All {
		header = append(tableWriter.Row{"Topology", "Lab Name"}, headerBase...)
		colConfigs = append(
			colConfigs,
			tableWriter.ColumnConfig{
				Number:    1,
				AutoMerge: true, VAlign: text.VAlignMiddle,
			},
			tableWriter.ColumnConfig{
				Number:    2, //nolint: mnd
				AutoMerge: true, VAlign: text.VAlignMiddle,
			},
		)
		if o.Inspect.Wide {
			colConfigs = append(colConfigs, tableWriter.ColumnConfig{
				Number:    3, //nolint: mnd
				AutoMerge: true, VAlign: text.VAlignMiddle,
			})
		}
	} else {
		header = headerBase

		colConfigs = append(colConfigs, tableWriter.ColumnConfig{
			Number:    1,
			AutoMerge: true, VAlign: text.VAlignMiddle,
		})
	}

	table.AppendHeader(header)

	if len(colConfigs) > 0 {
		table.SetColumnConfigs(colConfigs)
	}

	table.AppendRows(tabData)
	table.Render()
}

// csvHeader returns the header of the csv output. The netns column is a wide column.
func csvHeader(o *Options) string {
	header := "lab_name,labPath,absLabPath,name,container_id,image,kind,state,status," +
		"ipv4_address,ipv6_address,owner"
	if o.Inspect.Wide {
		header += ",netns"
	}

	return header
}

func printContainerInspectCSV(contDetails []clabtypes.ContainerDetails, o *Options) {
	var csv strings.Builder

	csv.WriteString(csvHeader(o) + "\n")

	for idx := range contDetails {
		d := &contDetails[idx]
		fmt.Fprintf(&csv, "%v,%v,%v,%v,%v,%v,%v,%v,%v,%v,%v,%v",
			d.LabName,
			d.LabPath,
			d.AbsLabPath,
			d.Name,
			d.ContainerID,
			d.Image,
			d.Kind,
			d.State,
			d.Status,
			d.IPv4Address,
			d.IPv6Address,
			d.Owner)

		if o.Inspect.Wide {
			fmt.Fprintf(&csv, ",%v", d.Netns)
		}

		csv.WriteString("\n")
	}

	fmt.Print(csv.String())
}

// PrintContainerInspect handles non-details output (table or grouped JSON summary).
func PrintContainerInspect(containers []clabruntime.GenericContainer, o *Options) error {
	contDetails := make([]clabtypes.ContainerDetails, 0, len(containers))

	// Gather summary details of each container
	netnsOwners := netnsOwnerNames(containers)

	for idx := range containers {
		absPath := containers[idx].Labels[clabconstants.TopoFile]

		shortPath, err := getShortestTopologyPath(absPath)
		if err != nil {
			log.Warnf(
				"failed to get relative topology path for container %s: %v, using raw path %q",
				containers[idx].Names[0],
				err,
				absPath,
			)

			shortPath = absPath // Use raw path as fallback for display
		}

		status := parseStatus(containers[idx].Status)

		cdet := clabtypes.ContainerDetails{
			LabName:     containers[idx].Labels[clabconstants.Containerlab],
			LabPath:     shortPath, // Relative or shortest path for table view
			AbsLabPath:  absPath,   // Absolute path for JSON view
			Image:       containers[idx].Image,
			State:       containers[idx].State,
			Status:      status,
			IPv4Address: containers[idx].GetContainerIPv4(),
			IPv6Address: containers[idx].GetContainerIPv6(),
			ContainerID: containers[idx].ShortID,
			// Only lab runtimes set the workload; it adds namespace, pod, container, node_uid,
			// exposed_ports and load_balancer_address to the JSON output.
			LabRuntimeWorkload: containers[idx].Workload,
		}

		if len(containers[idx].Names) > 0 {
			cdet.Name = containers[idx].Names[0]
		}

		// The network namespace is a wide field, so that the default view of a node only
		// shows the node itself and not its netns holder.
		if o.Inspect.Wide {
			cdet.Netns = netnsOf(&containers[idx], netnsOwners)
		}

		if group, ok := containers[idx].Labels[clabconstants.NodeGroup]; ok {
			cdet.Group = group
		}

		if kind, ok := containers[idx].Labels[clabconstants.NodeKind]; ok {
			cdet.Kind = kind
		}

		if owner, ok := containers[idx].Labels[clabconstants.Owner]; ok {
			cdet.Owner = owner
		}

		contDetails = append(contDetails, cdet)
	}

	// Sort summary details by lab name, then container name
	sort.Slice(contDetails, func(i, j int) bool {
		if contDetails[i].LabName == contDetails[j].LabName {
			return contDetails[i].Name < contDetails[j].Name
		}

		return contDetails[i].LabName < contDetails[j].LabName
	})

	switch o.Inspect.Format {
	case clabconstants.FormatJSON:
		err := printContainerInspectJSON(contDetails)
		if err != nil {
			return err
		}
	case "table":
		printContainerInspectTable(contDetails, o)
	case "csv":
		printContainerInspectCSV(contDetails, o)
	default:
		return fmt.Errorf("internal error: unhandled format %q", o.Inspect.Format)
	}

	return nil
}

const (
	containerNetworkModePrefix = "container:"
	// nsNetworkModePrefix is the podman network mode of a container that joins the network
	// namespace at a path.
	nsNetworkModePrefix = "ns:"
	// containerIDLen is the length of a full container ID, shortIDLen of its display form.
	containerIDLen = 64
	shortIDLen     = 12
)

// resolveNetworkModes replaces the container ID in the "container:<id>" network mode of the
// containers with the name of that container, when it is among the listed containers.
func resolveNetworkModes(containers []clabruntime.GenericContainer) {
	names := make(map[string]string, len(containers))

	for idx := range containers {
		if len(containers[idx].Names) == 0 {
			continue
		}

		names[containers[idx].ID] = containers[idx].Names[0]
		names[containers[idx].ShortID] = containers[idx].Names[0]
	}

	for idx := range containers {
		ref, ok := strings.CutPrefix(containers[idx].NetworkMode, containerNetworkModePrefix)
		if !ok {
			continue
		}

		switch name, ok := names[ref]; {
		case ok:
			containers[idx].NetworkMode = containerNetworkModePrefix + name
		case len(ref) == containerIDLen:
			// a container that is not listed, such as an external one.
			containers[idx].NetworkMode = containerNetworkModePrefix + ref[:shortIDLen]
		}
	}
}

// netnsOwnerNames returns the names of the containers whose network namespace is joined by
// other containers.
func netnsOwnerNames(containers []clabruntime.GenericContainer) map[string]bool {
	owners := make(map[string]bool)

	for idx := range containers {
		if ref, ok := strings.CutPrefix(
			containers[idx].NetworkMode, containerNetworkModePrefix,
		); ok {
			owners[ref] = true
		}
	}

	return owners
}

// netnsOf returns where the network namespace of a container comes from: the container or the
// path it joins, its own name when other containers join it, "host" or "none". It is empty when
// the container has a network namespace of its own that no other container joins.
func netnsOf(ctr *clabruntime.GenericContainer, owners map[string]bool) string {
	if ref, ok := strings.CutPrefix(ctr.NetworkMode, containerNetworkModePrefix); ok {
		return ref
	}

	if path, ok := strings.CutPrefix(ctr.NetworkMode, nsNetworkModePrefix); ok {
		return path
	}

	switch ctr.NetworkMode {
	case "host", "none":
		return ctr.NetworkMode
	}

	if len(ctr.Names) > 0 && owners[ctr.Names[0]] {
		return ctr.Names[0]
	}

	return ""
}

// netnsCell formats the network namespace of a container for the table view.
func netnsCell(d *clabtypes.ContainerDetails) string {
	switch d.Netns {
	case "":
		return "-"
	case d.Name:
		return d.Netns + " (holder)"
	default:
		return d.Netns
	}
}

// parseStatus extracts a simpler status string, focusing on health states.
func parseStatus(status string) string {
	switch {
	case strings.Contains(status, "unhealthy"):
		return "unhealthy"
	case strings.Contains(status, "health: starting"):
		return "health: starting"
	case strings.Contains(status, "healthy"):
		return "healthy"
	default:
		// Return original status if no specific health info found
		return status
	}
}

// ipWithoutPrefix removes the CIDR prefix length from an IP address string.
// Returns "N/A" if input contains "N/A".
// Returns original string if it doesn't contain exactly one "/".
func ipWithoutPrefix(ip string) string {
	if strings.Contains(ip, clabconstants.NotApplicable) {
		return ip
	}

	ipParts := strings.Split(ip, "/")
	if len(ipParts) != 2 { //nolint: mnd
		return ip // Return original if not in expected format "address/prefix"
	}

	return ipParts[0]
}
