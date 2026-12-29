// Copyright 2020 Nokia
// Licensed under the BSD 3-Clause License.
// SPDX-License-Identifier: BSD-3-Clause

package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/charmbracelet/log"
	tableWriter "github.com/jedib0t/go-pretty/v6/table"
	"github.com/jedib0t/go-pretty/v6/text"
	"github.com/spf13/cobra"
	clabconstants "github.com/srl-labs/containerlab/constants"
	clabcore "github.com/srl-labs/containerlab/core"
	clabexec "github.com/srl-labs/containerlab/exec"
	clabruntime "github.com/srl-labs/containerlab/runtime"
)

const (
	defaultSnapshotTimeout = 5 * time.Minute
	snapshotPollInterval   = 2 * time.Second

	snapshotStatusSuccess = "success"
	snapshotStatusFailed  = "failed"
	snapshotStatusSkipped = "skipped"

	snapshotDirMode       = 0o755
	snapshotFileMode      = 0o644
	snapshotLogChanSize   = 100
	snapshotLogBufferSize = 4096
)

type snapshotCopyFunc func(ctx context.Context, containerName, dstPath string) error

func snapshotCmd(o *Options) (*cobra.Command, error) {
	c := &cobra.Command{
		Use:   "snapshot",
		Short: "snapshot operations for vrnetlab-based nodes",
		Long: "snapshot command provides operations to save and manage VM snapshots " +
			"for vrnetlab-based nodes in your lab",
	}

	saveCmd := &cobra.Command{
		Use:   "save",
		Short: "save VM snapshots from running nodes",
		Long: "save creates snapshots of running vrnetlab-based VMs and saves them to disk.\n" +
			"Each node's snapshot is saved as {output-dir}/{nodename}.tar\n" +
			"Non-vrnetlab nodes are automatically skipped.",
		RunE: func(cmd *cobra.Command, _ []string) error {
			return snapshotSaveFn(cmd, o)
		},
	}

	saveCmd.Flags().StringVar(
		&o.ToolsSnapshot.OutputDir,
		"output-dir",
		o.ToolsSnapshot.OutputDir,
		"directory to save snapshot files (creates {dir}/{node}.tar)",
	)

	saveCmd.Flags().StringSliceVar(
		&o.Filter.NodeFilter,
		"node-filter",
		o.Filter.NodeFilter,
		"comma separated list of nodes to snapshot",
	)

	saveCmd.Flags().StringVar(
		&o.ToolsSnapshot.Format,
		"format",
		o.ToolsSnapshot.Format,
		"output format: table, json",
	)

	saveCmd.Flags().DurationVar(
		&o.ToolsSnapshot.Timeout,
		"timeout",
		o.ToolsSnapshot.Timeout,
		"timeout per node for snapshot creation",
	)

	c.AddCommand(saveCmd)
	return c, nil
}

func validateSnapshotFormat(format string) (string, error) {
	if format == "" {
		return clabconstants.FormatTable, nil
	}

	switch format {
	case clabconstants.FormatTable, clabconstants.FormatJSON:
		return format, nil
	default:
		return "", fmt.Errorf(
			"output format %q is not supported, use %q or %q",
			format,
			clabconstants.FormatTable,
			clabconstants.FormatJSON,
		)
	}
}

func snapshotSaveFn(cmd *cobra.Command, o *Options) error {
	format, err := validateSnapshotFormat(o.ToolsSnapshot.Format)
	if err != nil {
		return err
	}

	ctx := cmd.Context()

	// Initialize CLab
	c, err := clabcore.NewContainerLab(o.ToClabOptions()...)
	if err != nil {
		return err
	}

	// Create output directory
	if err := os.MkdirAll(o.ToolsSnapshot.OutputDir, snapshotDirMode); err != nil {
		return fmt.Errorf("failed to create output directory: %w", err)
	}

	// Get containers to snapshot (respects node-filter)
	containers, err := c.ListNodesContainersIgnoreNotFound(ctx)
	if err != nil {
		return err
	}

	if len(containers) == 0 {
		return fmt.Errorf("no containers found matching filters")
	}

	return runSnapshotSave(
		ctx,
		cmd.OutOrStdout(),
		containers,
		o.ToolsSnapshot.OutputDir,
		format,
		o.ToolsSnapshot.Timeout,
		dockerCopySnapshot,
	)
}

func runSnapshotSave(
	ctx context.Context,
	out io.Writer,
	containers []clabruntime.GenericContainer,
	outputDir string,
	format string,
	timeout time.Duration,
	copyFn snapshotCopyFunc,
) error {
	validFormat, err := validateSnapshotFormat(format)
	if err != nil {
		return err
	}

	collection := NewSnapshotCollection()

	var wg sync.WaitGroup

	log.Infof("Creating snapshots for %d node(s)...", len(containers))

	// Process each container concurrently
	for idx := range containers {
		wg.Add(1)

		go func(container clabruntime.GenericContainer) {
			defer wg.Done()

			nodeName := container.Labels[clabconstants.NodeName]
			outputPath := filepath.Join(outputDir, nodeName+".tar")

			result := createNodeSnapshot(ctx, container, outputPath, timeout, copyFn)
			collection.Add(result)

			logSnapshotResult(result)
		}(containers[idx])
	}

	wg.Wait()

	log.Infof("Summary: %s", collection.Summary())

	renderErr := writeSnapshotResults(out, collection.Results(), validFormat)
	saveErr := collection.Err()

	if renderErr != nil && saveErr != nil {
		return errors.Join(renderErr, saveErr)
	}

	if renderErr != nil {
		return renderErr
	}

	return saveErr
}

func logSnapshotResult(result *SnapshotResult) {
	switch {
	case result.Error != nil:
		log.Errorf("%s: %v", result.NodeName, result.Error)
	case result.Status == snapshotStatusSkipped:
		log.Infof("%s: skipping (%s)", result.NodeName, result.Reason)
	default:
		log.Info("snapshot saved",
			"node",
			result.NodeName,
			"path", result.SnapshotPath,
			"size", formatBytes(result.SizeBytes),
			"duration", result.Duration.Round(time.Second))
	}
}

// SnapshotResult represents the result of a snapshot operation for one node.
type SnapshotResult struct {
	NodeName     string
	Status       string // "success", "failed", "skipped"
	SnapshotPath string
	SizeBytes    int64
	Duration     time.Duration
	Error        error
	Reason       string
}

func (r *SnapshotResult) reasonText() string {
	if r.Reason != "" {
		return r.Reason
	}

	if r.Error != nil {
		return r.Error.Error()
	}

	return ""
}

type snapshotResultJSON struct {
	Node       string `json:"node"`
	Status     string `json:"status"`
	OutputPath string `json:"output_path"`
	SizeBytes  int64  `json:"size_bytes"`
	Duration   string `json:"duration"`
	Reason     string `json:"reason,omitempty"`
}

func writeSnapshotResults(w io.Writer, results []*SnapshotResult, format string) error {
	if format == clabconstants.FormatJSON {
		return writeSnapshotResultsJSON(w, results)
	}

	return writeSnapshotResultsTable(w, results)
}

func writeSnapshotResultsJSON(w io.Writer, results []*SnapshotResult) error {
	items := make([]snapshotResultJSON, 0, len(results))

	for _, r := range results {
		items = append(items, snapshotResultJSON{
			Node:       r.NodeName,
			Status:     r.Status,
			OutputPath: r.SnapshotPath,
			SizeBytes:  r.SizeBytes,
			Duration:   formatSnapshotDuration(r.Duration),
			Reason:     r.reasonText(),
		})
	}

	data, err := json.MarshalIndent(items, "", "  ")
	if err != nil {
		return fmt.Errorf("failed to marshal snapshot results to JSON: %w", err)
	}

	_, err = fmt.Fprintln(w, string(data))

	return err
}

func writeSnapshotResultsTable(w io.Writer, results []*SnapshotResult) error {
	table := tableWriter.NewWriter()
	table.SetStyle(tableWriter.StyleRounded)
	table.Style().Format.Header = text.FormatTitle
	table.Style().Format.HeaderAlign = text.AlignCenter
	table.AppendHeader(tableWriter.Row{
		"Node",
		"Status",
		"Output Path",
		"Size",
		"Duration",
		"Reason",
	})

	for _, r := range results {
		outputPath := r.SnapshotPath
		if outputPath == "" {
			outputPath = clabconstants.NotApplicable
		}

		size := clabconstants.NotApplicable
		if r.Status == snapshotStatusSuccess {
			size = formatBytes(r.SizeBytes)
		}

		reason := r.reasonText()
		if reason == "" {
			reason = clabconstants.NotApplicable
		}

		table.AppendRow(tableWriter.Row{
			r.NodeName,
			r.Status,
			outputPath,
			size,
			formatSnapshotDuration(r.Duration),
			reason,
		})
	}

	rendered := table.Render()
	if rendered == "" {
		return nil
	}

	_, err := fmt.Fprintln(w, rendered)

	return err
}

func formatSnapshotDuration(d time.Duration) string {
	if d <= 0 {
		return "0s"
	}

	return d.Round(time.Millisecond).String()
}

// SnapshotCollection aggregates results from multiple node snapshot operations.
type SnapshotCollection struct {
	results map[string]*SnapshotResult
	m       sync.RWMutex
}

// NewSnapshotCollection creates a new snapshot collection.
func NewSnapshotCollection() *SnapshotCollection {
	return &SnapshotCollection{
		results: make(map[string]*SnapshotResult),
	}
}

// Add adds a snapshot result to the collection.
func (sc *SnapshotCollection) Add(result *SnapshotResult) {
	sc.m.Lock()
	defer sc.m.Unlock()
	sc.results[result.NodeName] = result
}

// Results returns all snapshot results sorted deterministically by node name.
func (sc *SnapshotCollection) Results() []*SnapshotResult {
	sc.m.RLock()
	defer sc.m.RUnlock()

	results := make([]*SnapshotResult, 0, len(sc.results))
	for _, r := range sc.results {
		results = append(results, r)
	}

	slices.SortFunc(results, func(a, b *SnapshotResult) int {
		return strings.Compare(a.NodeName, b.NodeName)
	})

	return results
}

// Err returns an error if any node snapshot failed, or nil otherwise.
func (sc *SnapshotCollection) Err() error {
	results := sc.Results()

	var failedNodes []string

	for _, r := range results {
		if r.Status == snapshotStatusFailed {
			failedNodes = append(failedNodes, r.NodeName)
		}
	}

	if len(failedNodes) == 0 {
		return nil
	}

	return fmt.Errorf(
		"snapshot save failed for %d node(s): %s",
		len(failedNodes),
		strings.Join(failedNodes, ", "),
	)
}

// Summary returns a summary string of the snapshot operations.
func (sc *SnapshotCollection) Summary() string {
	sc.m.RLock()
	defer sc.m.RUnlock()

	var success, failed, skipped int

	var totalSize int64

	for _, r := range sc.results {
		switch r.Status {
		case snapshotStatusSuccess:
			success++
			totalSize += r.SizeBytes
		case snapshotStatusFailed:
			failed++
		case snapshotStatusSkipped:
			skipped++
		}
	}

	return fmt.Sprintf("%d succeeded, %d failed, %d skipped (%s total)",
		success, failed, skipped, formatBytes(totalSize))
}

// createNodeSnapshot creates a snapshot for a single node.
func createNodeSnapshot(
	ctx context.Context,
	container clabruntime.GenericContainer,
	outputPath string,
	timeout time.Duration,
	copyFn snapshotCopyFunc,
) *SnapshotResult {
	start := time.Now()
	result := &SnapshotResult{
		NodeName: container.Labels[clabconstants.NodeName],
	}

	// Check if this is a vrnetlab node
	if !isVrnetlabNode(container) {
		kind := container.Labels[clabconstants.NodeKind]
		result.Status = snapshotStatusSkipped
		result.Reason = fmt.Sprintf(
			"not a vrnetlab node (kind=%s, image=%s)",
			kind,
			container.Image,
		)
		result.Duration = time.Since(start)

		return result
	}

	if len(container.Names) == 0 {
		return failSnapshotResult(result, start, fmt.Errorf("container has no name"))
	}

	if container.Runtime == nil {
		return failSnapshotResult(result, start,
			fmt.Errorf("container runtime is unavailable"))
	}

	containerName := container.Names[0]
	runtime := container.Runtime

	// 1. Trigger snapshot creation
	log.Debugf("%s: triggering snapshot creation", result.NodeName)

	execCmd := clabexec.NewExecCmdFromSlice([]string{"touch", "/snapshot-save"})
	if err := runtime.ExecNotWait(ctx, containerName, execCmd); err != nil {
		return failSnapshotResult(
			result,
			start,
			fmt.Errorf("failed to trigger snapshot: %w", err),
		)
	}

	// 2. Wait for snapshot to complete
	log.Debugf("%s: waiting for snapshot completion", result.NodeName)

	if err := waitForSnapshotFile(ctx, runtime, containerName, timeout); err != nil {
		return failSnapshotResult(result, start, err)
	}

	// 3. Copy snapshot from container to host atomically
	log.Debugf("%s: copying snapshot to host", result.NodeName)

	if err := copySnapshotAtomically(ctx, containerName, outputPath, copyFn); err != nil {
		return failSnapshotResult(
			result,
			start,
			fmt.Errorf("failed to copy snapshot: %w", err),
		)
	}

	fi, err := os.Stat(outputPath)
	if err != nil {
		return failSnapshotResult(
			result,
			start,
			fmt.Errorf("failed to stat saved snapshot: %w", err),
		)
	}

	result.SnapshotPath = outputPath
	result.SizeBytes = fi.Size()
	result.Status = snapshotStatusSuccess
	result.Duration = time.Since(start)

	return result
}

func failSnapshotResult(
	result *SnapshotResult,
	start time.Time,
	err error,
) *SnapshotResult {
	result.Status = snapshotStatusFailed
	result.Error = err
	result.Reason = err.Error()
	result.Duration = time.Since(start)

	return result
}

// waitForSnapshotFile waits for vrnetlab to complete snapshot creation by monitoring logs.
// Vrnetlab logs "Snapshot saved to /snapshot-output.tar" when the snapshot is complete.
func waitForSnapshotFile(
	ctx context.Context,
	runtime clabruntime.ContainerRuntime,
	containerName string,
	timeout time.Duration,
) error {
	streamCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	logReader, err := runtime.StreamLogs(streamCtx, containerName)
	if err != nil {
		return fmt.Errorf("failed to stream logs: %w", err)
	}
	defer logReader.Close()

	logScanner := make(chan string, snapshotLogChanSize)
	errChan := make(chan error, 1)

	go readSnapshotLogs(streamCtx, logReader, logScanner, errChan)

	timer := time.NewTimer(timeout)
	defer timer.Stop()

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()

		case err := <-errChan:
			return fmt.Errorf("error reading logs: %w", err)

		case line, ok := <-logScanner:
			if !ok {
				return fmt.Errorf("log stream closed before snapshot completed")
			}

			if strings.Contains(line, "Snapshot save failed:") {
				return fmt.Errorf("snapshot save failed: %s", line)
			}

			if strings.Contains(line, "Snapshot saved to /snapshot-output.tar") {
				log.Debugf("%s: snapshot creation complete", containerName)
				return nil
			}

			if strings.Contains(line, "ERROR") || strings.Contains(line, "Error") {
				log.Debugf("%s: %s", containerName, line)
			}

		case <-timer.C:
			return fmt.Errorf("timeout waiting for snapshot after %v", timeout)
		}
	}
}

func readSnapshotLogs(
	ctx context.Context,
	logReader io.Reader,
	logScanner chan<- string,
	errChan chan<- error,
) {
	defer close(logScanner)

	buf := make([]byte, snapshotLogBufferSize)

	var partial string

	for {
		n, err := logReader.Read(buf)
		if n > 0 {
			text := partial + string(buf[:n])
			lines := strings.Split(text, "\n")
			partial = lines[len(lines)-1]

			for i := 0; i < len(lines)-1; i++ {
				select {
				case logScanner <- lines[i]:
				case <-ctx.Done():
					return
				}
			}
		}

		if err != nil {
			if partial != "" {
				select {
				case logScanner <- partial:
				case <-ctx.Done():
					return
				}
			}

			if !errors.Is(err, io.EOF) {
				errChan <- err
			}

			return
		}
	}
}

// copySnapshotAtomically copies the snapshot to a temp file in the destination directory
// and replaces outputPath only after the copy succeeds.
func copySnapshotAtomically(
	ctx context.Context,
	containerName string,
	outputPath string,
	copyFn snapshotCopyFunc,
) error {
	dir := filepath.Dir(outputPath)
	base := filepath.Base(outputPath)

	tmpFile, err := os.CreateTemp(dir, "."+base+".tmp-*")
	if err != nil {
		return fmt.Errorf("failed to create temporary snapshot file: %w", err)
	}

	tmpPath := tmpFile.Name()
	keepTmp := false

	defer func() {
		if !keepTmp {
			_ = os.Remove(tmpPath)
		}
	}()

	if err := tmpFile.Close(); err != nil {
		return fmt.Errorf("failed to close temporary snapshot file: %w", err)
	}

	if err := os.Chmod(tmpPath, snapshotFileMode); err != nil {
		return fmt.Errorf("failed to set permissions on temporary snapshot file: %w", err)
	}

	if err := copyFn(ctx, containerName, tmpPath); err != nil {
		return err
	}

	fi, err := os.Stat(tmpPath)
	if err != nil {
		return fmt.Errorf("failed to stat temporary snapshot file: %w", err)
	}

	if !fi.Mode().IsRegular() {
		return fmt.Errorf("temporary snapshot path %q is not a regular file", tmpPath)
	}

	if err := os.Rename(tmpPath, outputPath); err != nil {
		return fmt.Errorf("failed to replace snapshot file %q: %w", outputPath, err)
	}

	keepTmp = true

	return nil
}

func dockerCopySnapshot(ctx context.Context, containerName, dstPath string) error {
	// Use docker cp command to copy snapshot from container
	// vrnetlab saves to /snapshot-output.tar when triggered by /snapshot-save
	cmd := exec.CommandContext(ctx, "docker", "cp",
		containerName+":/snapshot-output.tar",
		dstPath)

	if output, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("docker cp failed: %w, output: %s", err, string(output))
	}

	return nil
}

// isVrnetlabKind checks if a node is a vrnetlab-based node.
// It checks if the node's image starts with "vrnetlab/".
func isVrnetlabNode(container clabruntime.GenericContainer) bool {
	// Check if image starts with vrnetlab/
	return strings.HasPrefix(container.Image, "vrnetlab/")
}

// formatBytes formats bytes into human-readable format.
func formatBytes(bytes int64) string {
	const unit = 1024
	if bytes < unit {
		return fmt.Sprintf("%d B", bytes)
	}
	div, exp := int64(unit), 0
	for n := bytes / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(bytes)/float64(div), "KMGTPE"[exp])
}
