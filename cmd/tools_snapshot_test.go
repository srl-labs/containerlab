// Copyright 2020 Nokia
// Licensed under the BSD 3-Clause License.
// SPDX-License-Identifier: BSD-3-Clause

package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	clabconstants "github.com/srl-labs/containerlab/constants"
	clabexec "github.com/srl-labs/containerlab/exec"
	clabruntime "github.com/srl-labs/containerlab/runtime"
)

type fakeSnapshotRuntime struct {
	clabruntime.ContainerRuntime
	execErr     error
	logContents string
	logDelay    time.Duration
	streamErr   error
	triggered   bool
}

func (f *fakeSnapshotRuntime) ExecNotWait(_ context.Context, _ string, _ *clabexec.ExecCmd) error {
	f.triggered = true
	return f.execErr
}

func (f *fakeSnapshotRuntime) StreamLogs(ctx context.Context, _ string) (io.ReadCloser, error) {
	if f.streamErr != nil {
		return nil, f.streamErr
	}

	if f.logDelay > 0 {
		pr, pw := io.Pipe()

		go func() {
			defer pw.Close()

			timer := time.NewTimer(f.logDelay)
			defer timer.Stop()

			select {
			case <-ctx.Done():
				return
			case <-timer.C:
				_, _ = io.WriteString(pw, f.logContents)
			}
		}()

		return pr, nil
	}

	return io.NopCloser(strings.NewReader(f.logContents)), nil
}

func TestValidateSnapshotFormat(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		input   string
		want    string
		wantErr bool
	}{
		{name: "empty defaults to table", input: "", want: clabconstants.FormatTable},
		{name: "table", input: "table", want: clabconstants.FormatTable},
		{name: "json", input: "json", want: clabconstants.FormatJSON},
		{name: "yaml rejected", input: "yaml", wantErr: true},
		{name: "uppercase rejected", input: "JSON", wantErr: true},
	}

	for _, tc := range tests {
		got, err := validateSnapshotFormat(tc.input)
		if tc.wantErr {
			if err == nil {
				t.Errorf("%s: expected error for format %q, got nil", tc.name, tc.input)
			}

			continue
		}

		if err != nil {
			t.Errorf("%s: unexpected error: %v", tc.name, err)
		}

		if got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestSnapshotSaveRejectsUnsupportedFormatBeforeRunning(t *testing.T) {
	t.Parallel()

	outDir := filepath.Join(t.TempDir(), "should-not-be-created")
	o := &Options{
		ToolsSnapshot: &ToolsSnapshotOptions{
			OutputDir: outDir,
			Format:    "yaml",
			Timeout:   time.Second,
		},
		Filter: &FilterOptions{},
	}

	cmd, err := snapshotCmd(o)
	if err != nil {
		t.Fatalf("snapshotCmd failed: %v", err)
	}

	saveCmd, _, err := cmd.Find([]string{"save"})
	if err != nil {
		t.Fatalf("failed to find save subcommand: %v", err)
	}

	err = snapshotSaveFn(saveCmd, o)
	if err == nil {
		t.Fatal("expected error for unsupported format, got nil")
	}

	if !strings.Contains(err.Error(), "not supported") {
		t.Fatalf("unexpected error: %v", err)
	}

	if _, statErr := os.Stat(outDir); !os.IsNotExist(statErr) {
		t.Fatalf("output directory %q should not have been created on invalid format", outDir)
	}
}

func TestSnapshotCollectionDeterministicOrderAndErr(t *testing.T) {
	t.Parallel()

	col := NewSnapshotCollection()
	col.Add(&SnapshotResult{NodeName: "r3", Status: snapshotStatusSkipped, Reason: "not vrnetlab"})
	col.Add(&SnapshotResult{NodeName: "r1", Status: snapshotStatusSuccess, SizeBytes: 2048})
	col.Add(&SnapshotResult{NodeName: "r2", Status: snapshotStatusSuccess, SizeBytes: 1024})

	results := col.Results()
	if len(results) != 3 {
		t.Fatalf("got %d results, want 3", len(results))
	}

	if results[0].NodeName != "r1" || results[1].NodeName != "r2" || results[2].NodeName != "r3" {
		t.Fatalf("unexpected order: %s, %s, %s",
			results[0].NodeName, results[1].NodeName, results[2].NodeName)
	}

	if err := col.Err(); err != nil {
		t.Fatalf("expected nil error when only success/skipped, got: %v", err)
	}

	if got := col.Summary(); got != "2 succeeded, 0 failed, 1 skipped (3.0 KB total)" {
		t.Fatalf("unexpected summary: %q", got)
	}

	col.Add(&SnapshotResult{
		NodeName: "r2",
		Status:   snapshotStatusFailed,
		Error:    errors.New("boom"),
		Reason:   "boom",
	})
	col.Add(&SnapshotResult{
		NodeName: "r0",
		Status:   snapshotStatusFailed,
		Error:    errors.New("timeout"),
		Reason:   "timeout",
	})

	err := col.Err()
	if err == nil {
		t.Fatal("expected non-nil error when nodes failed")
	}

	if got := err.Error(); got != "snapshot save failed for 2 node(s): r0, r2" {
		t.Fatalf("unexpected collection error: %q", got)
	}
}

func TestWriteSnapshotResultsJSONAndTable(t *testing.T) {
	t.Parallel()

	results := []*SnapshotResult{
		{
			NodeName:     "r1",
			Status:       snapshotStatusSuccess,
			SnapshotPath: "./snapshots/r1.tar",
			SizeBytes:    2048,
			Duration:     1500 * time.Millisecond,
		},
		{
			NodeName: "r2",
			Status:   snapshotStatusFailed,
			Duration: 250 * time.Millisecond,
			Error:    errors.New("snapshot save failed: fixture failure"),
		},
		{
			NodeName: "srl1",
			Status:   snapshotStatusSkipped,
			Duration: 0,
			Reason:   "not a vrnetlab node (kind=nokia_srlinux, image=ghcr.io/nokia/srlinux)",
		},
	}

	var jsonBuf bytes.Buffer
	if err := writeSnapshotResults(&jsonBuf, results, clabconstants.FormatJSON); err != nil {
		t.Fatalf("writeSnapshotResults(json) failed: %v", err)
	}

	var decoded []snapshotResultJSON
	if err := json.Unmarshal(jsonBuf.Bytes(), &decoded); err != nil {
		t.Fatalf("invalid JSON output: %v\n%s", err, jsonBuf.String())
	}

	if len(decoded) != 3 {
		t.Fatalf("got %d JSON items, want 3", len(decoded))
	}

	if decoded[0].Node != "r1" || decoded[0].Status != snapshotStatusSuccess ||
		decoded[0].OutputPath != "./snapshots/r1.tar" || decoded[0].SizeBytes != 2048 ||
		decoded[0].Duration != "1.5s" || decoded[0].Reason != "" {
		t.Fatalf("unexpected first JSON item: %+v", decoded[0])
	}

	if decoded[1].Node != "r2" || decoded[1].Status != snapshotStatusFailed ||
		decoded[1].OutputPath != "" || decoded[1].SizeBytes != 0 ||
		decoded[1].Duration != "250ms" ||
		decoded[1].Reason != "snapshot save failed: fixture failure" {
		t.Fatalf("unexpected second JSON item: %+v", decoded[1])
	}

	if decoded[2].Node != "srl1" || decoded[2].Status != snapshotStatusSkipped ||
		decoded[2].OutputPath != "" || decoded[2].Duration != "0s" ||
		!strings.Contains(decoded[2].Reason, "not a vrnetlab node") {
		t.Fatalf("unexpected third JSON item: %+v", decoded[2])
	}

	var emptyBuf bytes.Buffer
	if err := writeSnapshotResults(&emptyBuf, nil, clabconstants.FormatJSON); err != nil {
		t.Fatalf("writeSnapshotResults(empty json) failed: %v", err)
	}

	if strings.TrimSpace(emptyBuf.String()) != "[]" {
		t.Fatalf("expected empty JSON array [], got %q", emptyBuf.String())
	}

	var tableBuf bytes.Buffer
	if err := writeSnapshotResults(&tableBuf, results, clabconstants.FormatTable); err != nil {
		t.Fatalf("writeSnapshotResults(table) failed: %v", err)
	}

	tableOut := tableBuf.String()
	for _, want := range []string{
		"Node", "Status", "Output Path", "Size", "Duration", "Reason",
		"r1", "./snapshots/r1.tar", "2.0 KB", "1.5s",
		"r2", "failed", "fixture failure",
		"srl1", "skipped", "not a vrnetlab node",
	} {
		if !strings.Contains(tableOut, want) {
			t.Errorf("table output missing %q:\n%s", want, tableOut)
		}
	}

	writeErr := errors.New("broken pipe")
	err := writeSnapshotResults(failingWriter{err: writeErr}, results, clabconstants.FormatTable)
	if !errors.Is(err, writeErr) {
		t.Fatalf("writeSnapshotResults(table) error = %v, want %v", err, writeErr)
	}
}

type failingWriter struct {
	err error
}

func (f failingWriter) Write(_ []byte) (int, error) {
	return 0, f.err
}

func TestCopySnapshotAtomically(t *testing.T) {
	t.Parallel()

	t.Run("replaces existing snapshot atomically on success", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		target := filepath.Join(dir, "r1.tar")

		if err := os.WriteFile(target, []byte("old-snapshot"), snapshotFileMode); err != nil {
			t.Fatal(err)
		}

		copyFn := func(_ context.Context, _, dstPath string) error {
			if dstPath == target {
				t.Error("copyFn should write to a temporary file, not directly to target")
			}

			if filepath.Dir(dstPath) != dir {
				t.Errorf("temp file dir = %q, want %q", filepath.Dir(dstPath), dir)
			}

			return os.WriteFile(dstPath, []byte("new-snapshot-data"), snapshotFileMode)
		}

		if err := copySnapshotAtomically(
			context.Background(),
			"clab-r1",
			target,
			copyFn,
		); err != nil {
			t.Fatalf("copySnapshotAtomically failed: %v", err)
		}

		got, err := os.ReadFile(target)
		if err != nil {
			t.Fatal(err)
		}

		if string(got) != "new-snapshot-data" {
			t.Fatalf("target content = %q, want %q", string(got), "new-snapshot-data")
		}

		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}

		if len(entries) != 1 || entries[0].Name() != "r1.tar" {
			t.Fatalf("unexpected files left in dir: %v", entries)
		}
	})

	t.Run("preserves existing snapshot and cleans temp file on failure", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		target := filepath.Join(dir, "r1.tar")

		if err := os.WriteFile(target, []byte("good-snapshot"), snapshotFileMode); err != nil {
			t.Fatal(err)
		}

		oldTime := time.Now().Add(-2 * time.Minute).Truncate(time.Second)
		if err := os.Chtimes(target, oldTime, oldTime); err != nil {
			t.Fatal(err)
		}

		copyFn := func(_ context.Context, _, dstPath string) error {
			_ = os.WriteFile(dstPath, []byte("partial-corrupt-data"), snapshotFileMode)
			return errors.New("docker cp failed: connection reset")
		}

		err := copySnapshotAtomically(context.Background(), "clab-r1", target, copyFn)
		if err == nil {
			t.Fatal("expected error from copySnapshotAtomically, got nil")
		}

		got, readErr := os.ReadFile(target)
		if readErr != nil {
			t.Fatal(readErr)
		}

		if string(got) != "good-snapshot" {
			t.Fatalf("existing snapshot was modified: got %q", string(got))
		}

		fi, statErr := os.Stat(target)
		if statErr != nil {
			t.Fatal(statErr)
		}

		if !fi.ModTime().Equal(oldTime) {
			t.Fatalf("existing snapshot mtime changed: got %v, want %v", fi.ModTime(), oldTime)
		}

		entries, readDirErr := os.ReadDir(dir)
		if readDirErr != nil {
			t.Fatal(readDirErr)
		}

		if len(entries) != 1 || entries[0].Name() != "r1.tar" {
			t.Fatalf("temporary file was not cleaned up: %v", entries)
		}
	})

	t.Run("leaves no artifact when initial copy fails", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		target := filepath.Join(dir, "r2.tar")

		copyFn := func(_ context.Context, _, _ string) error {
			return errors.New("copy failed")
		}

		if err := copySnapshotAtomically(
			context.Background(),
			"clab-r2",
			target,
			copyFn,
		); err == nil {
			t.Fatal("expected error, got nil")
		}

		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}

		if len(entries) != 0 {
			t.Fatalf("expected empty directory, found %v", entries)
		}
	})
}

func TestRunSnapshotSaveOutcomes(t *testing.T) {
	t.Parallel()

	t.Run("success and skipped non-vrnetlab returns nil", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		rtOK := &fakeSnapshotRuntime{
			logContents: "Starting snapshot...\nSnapshot saved to /snapshot-output.tar\n",
		}

		containers := []clabruntime.GenericContainer{
			{
				Names: []string{"clab-lab-srl1"},
				Image: "ghcr.io/nokia/srlinux:latest",
				Labels: map[string]string{
					clabconstants.NodeName: "srl1",
					clabconstants.NodeKind: "nokia_srlinux",
				},
				Runtime: rtOK,
			},
			{
				Names: []string{"clab-lab-r1"},
				Image: "vrnetlab/vr-sros:latest",
				Labels: map[string]string{
					clabconstants.NodeName: "r1",
					clabconstants.NodeKind: "vr-sros",
				},
				Runtime: rtOK,
			},
		}

		copyFn := func(_ context.Context, _, dstPath string) error {
			return os.WriteFile(dstPath, []byte("r1-tar-bytes"), snapshotFileMode)
		}

		var out bytes.Buffer
		err := runSnapshotSave(
			context.Background(),
			&out,
			containers,
			dir,
			clabconstants.FormatJSON,
			time.Second,
			copyFn,
		)
		if err != nil {
			t.Fatalf("expected nil error, got: %v", err)
		}

		var decoded []snapshotResultJSON
		if err := json.Unmarshal(out.Bytes(), &decoded); err != nil {
			t.Fatalf("invalid JSON: %v\n%s", err, out.String())
		}

		if len(decoded) != 2 {
			t.Fatalf("got %d results, want 2", len(decoded))
		}

		// Deterministic alphabetical order: r1 then srl1
		if decoded[0].Node != "r1" || decoded[0].Status != snapshotStatusSuccess ||
			decoded[0].SizeBytes != int64(len("r1-tar-bytes")) ||
			decoded[0].OutputPath != filepath.Join(dir, "r1.tar") {
			t.Fatalf("unexpected r1 result: %+v", decoded[0])
		}

		if decoded[1].Node != "srl1" || decoded[1].Status != snapshotStatusSkipped ||
			decoded[1].OutputPath != "" {
			t.Fatalf("unexpected srl1 result: %+v", decoded[1])
		}
	})

	t.Run(
		"partial failure returns error, emits JSON, and preserves prior snapshot",
		func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()
			existingR2 := filepath.Join(dir, "r2.tar")
			if err := os.WriteFile(
				existingR2,
				[]byte("previous-r2-snapshot"),
				snapshotFileMode,
			); err != nil {
				t.Fatal(err)
			}

			rtOK := &fakeSnapshotRuntime{
				logContents: "Snapshot saved to /snapshot-output.tar\n",
			}
			rtFail := &fakeSnapshotRuntime{
				logContents: "Snapshot save failed: fixture failure\n",
			}
			rtTimeout := &fakeSnapshotRuntime{
				logDelay:    500 * time.Millisecond,
				logContents: "still running...\n",
			}

			containers := []clabruntime.GenericContainer{
				{
					Names: []string{"clab-lab-r3"},
					Image: "vrnetlab/vr-sros:latest",
					Labels: map[string]string{
						clabconstants.NodeName: "r3",
						clabconstants.NodeKind: "vr-sros",
					},
					Runtime: rtTimeout,
				},
				{
					Names: []string{"clab-lab-r2"},
					Image: "vrnetlab/vr-sros:latest",
					Labels: map[string]string{
						clabconstants.NodeName: "r2",
						clabconstants.NodeKind: "vr-sros",
					},
					Runtime: rtFail,
				},
				{
					Names: []string{"clab-lab-r1"},
					Image: "vrnetlab/vr-sros:latest",
					Labels: map[string]string{
						clabconstants.NodeName: "r1",
						clabconstants.NodeKind: "vr-sros",
					},
					Runtime: rtOK,
				},
				{
					Names: []string{"clab-lab-srl1"},
					Image: "ghcr.io/nokia/srlinux:latest",
					Labels: map[string]string{
						clabconstants.NodeName: "srl1",
						clabconstants.NodeKind: "nokia_srlinux",
					},
					Runtime: rtOK,
				},
			}

			copyFn := func(_ context.Context, _, dstPath string) error {
				return os.WriteFile(dstPath, []byte("fresh-r1"), snapshotFileMode)
			}

			var out bytes.Buffer
			err := runSnapshotSave(
				context.Background(),
				&out,
				containers,
				dir,
				clabconstants.FormatJSON,
				50*time.Millisecond,
				copyFn,
			)
			if err == nil {
				t.Fatal("expected non-nil error on partial failure")
			}

			if !strings.Contains(err.Error(), "r2, r3") {
				t.Fatalf("expected failed nodes r2, r3 in error, got: %v", err)
			}

			var decoded []snapshotResultJSON
			if unmarshalErr := json.Unmarshal(out.Bytes(), &decoded); unmarshalErr != nil {
				t.Fatalf("invalid JSON: %v\n%s", unmarshalErr, out.String())
			}

			if len(decoded) != 4 {
				t.Fatalf("got %d results, want 4", len(decoded))
			}

			if decoded[0].Node != "r1" || decoded[0].Status != snapshotStatusSuccess {
				t.Fatalf("unexpected r1 result: %+v", decoded[0])
			}

			if decoded[1].Node != "r2" || decoded[1].Status != snapshotStatusFailed ||
				decoded[1].OutputPath != "" || !strings.Contains(decoded[1].Reason, "fixture failure") {
				t.Fatalf("unexpected r2 result: %+v", decoded[1])
			}

			if decoded[2].Node != "r3" || decoded[2].Status != snapshotStatusFailed ||
				decoded[2].OutputPath != "" || !strings.Contains(decoded[2].Reason, "timeout") {
				t.Fatalf("unexpected r3 result: %+v", decoded[2])
			}

			if decoded[3].Node != "srl1" || decoded[3].Status != snapshotStatusSkipped {
				t.Fatalf("unexpected srl1 result: %+v", decoded[3])
			}

			// Successful node snapshot exists.
			gotR1, readErr := os.ReadFile(filepath.Join(dir, "r1.tar"))
			if readErr != nil || string(gotR1) != "fresh-r1" {
				t.Fatalf("expected r1.tar to be saved, got %q, err=%v", string(gotR1), readErr)
			}

			// Previous snapshot for failed node r2 is preserved intact.
			gotR2, readErr := os.ReadFile(existingR2)
			if readErr != nil || string(gotR2) != "previous-r2-snapshot" {
				t.Fatalf("expected r2.tar to be preserved, got %q, err=%v", string(gotR2), readErr)
			}
		},
	)

	t.Run("copy error returns non-zero and preserves previous snapshot", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		existingR1 := filepath.Join(dir, "r1.tar")
		if err := os.WriteFile(existingR1, []byte("previous-r1"), snapshotFileMode); err != nil {
			t.Fatal(err)
		}

		rtOK := &fakeSnapshotRuntime{
			logContents: "Snapshot saved to /snapshot-output.tar\n",
		}

		containers := []clabruntime.GenericContainer{
			{
				Names: []string{"clab-lab-r1"},
				Image: "vrnetlab/vr-sros:latest",
				Labels: map[string]string{
					clabconstants.NodeName: "r1",
					clabconstants.NodeKind: "vr-sros",
				},
				Runtime: rtOK,
			},
		}

		copyFn := func(_ context.Context, _, dstPath string) error {
			_ = os.WriteFile(dstPath, []byte("corrupt-half-write"), snapshotFileMode)
			return errors.New("docker cp failed: unexpected EOF")
		}

		var out bytes.Buffer
		err := runSnapshotSave(
			context.Background(),
			&out,
			containers,
			dir,
			clabconstants.FormatJSON,
			time.Second,
			copyFn,
		)
		if err == nil {
			t.Fatal("expected non-nil error on copy failure")
		}

		var decoded []snapshotResultJSON
		if unmarshalErr := json.Unmarshal(out.Bytes(), &decoded); unmarshalErr != nil {
			t.Fatalf("invalid JSON: %v\n%s", unmarshalErr, out.String())
		}

		if len(decoded) != 1 || decoded[0].Status != snapshotStatusFailed ||
			decoded[0].OutputPath != "" || !strings.Contains(decoded[0].Reason, "failed to copy snapshot") {
			t.Fatalf("unexpected result: %+v", decoded)
		}

		gotR1, readErr := os.ReadFile(existingR1)
		if readErr != nil || string(gotR1) != "previous-r1" {
			t.Fatalf("expected r1.tar to be preserved, got %q, err=%v", string(gotR1), readErr)
		}
	})

	t.Run("table write failure propagates from runSnapshotSave", func(t *testing.T) {
		t.Parallel()

		rt := &fakeSnapshotRuntime{
			logContents: "Snapshot saved to /snapshot-output.tar\n",
		}

		containers := []clabruntime.GenericContainer{
			{
				Names: []string{"clab-lab-r1"},
				Image: "vrnetlab/vr-sros:latest",
				Labels: map[string]string{
					clabconstants.NodeName: "r1",
					clabconstants.NodeKind: "vr-sros",
				},
				Runtime: rt,
			},
		}

		copyFn := func(_ context.Context, _, dstPath string) error {
			return os.WriteFile(dstPath, []byte("snapshot-data"), snapshotFileMode)
		}

		writeErr := errors.New("stdout write failed")
		err := runSnapshotSave(
			context.Background(),
			failingWriter{err: writeErr},
			containers,
			t.TempDir(),
			clabconstants.FormatTable,
			time.Second,
			copyFn,
		)
		if !errors.Is(err, writeErr) {
			t.Fatalf("runSnapshotSave(table) error = %v, want %v", err, writeErr)
		}
	})

	t.Run("unsupported format rejected without triggering snapshots", func(t *testing.T) {
		t.Parallel()

		rt := &fakeSnapshotRuntime{
			logContents: "Snapshot saved to /snapshot-output.tar\n",
		}

		containers := []clabruntime.GenericContainer{
			{
				Names: []string{"clab-lab-r1"},
				Image: "vrnetlab/vr-sros:latest",
				Labels: map[string]string{
					clabconstants.NodeName: "r1",
					clabconstants.NodeKind: "vr-sros",
				},
				Runtime: rt,
			},
		}

		var out bytes.Buffer
		err := runSnapshotSave(
			context.Background(),
			&out,
			containers,
			t.TempDir(),
			"csv",
			time.Second,
			dockerCopySnapshot,
		)
		if err == nil {
			t.Fatal("expected error for unsupported format")
		}

		if rt.triggered {
			t.Fatal("snapshot should not have been triggered for unsupported format")
		}
	})
}
