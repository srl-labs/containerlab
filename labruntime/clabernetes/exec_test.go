package clabernetes

import (
	"bytes"
	"context"
	"errors"
	"testing"

	"k8s.io/client-go/tools/remotecommand"
)

// cancelledExecutor acts like client-go's executors when the context ends during an exec:
// StreamWithContext returns at once, while the goroutine copying the output keeps writing.
type cancelledExecutor struct {
	remotecommand.Executor
	copied chan struct{}
}

func (e *cancelledExecutor) StreamWithContext(
	ctx context.Context,
	options remotecommand.StreamOptions,
) error {
	started := make(chan struct{})
	go func() {
		defer close(e.copied)

		_, _ = options.Stdout.Write([]byte("partial"))
		close(started)

		for range 1000 {
			_, _ = options.Stdout.Write([]byte(" output"))
			_, _ = options.Stderr.Write([]byte(" output"))
		}
	}()

	<-started
	<-ctx.Done()

	return ctx.Err()
}

// The race of reading the output while it is copied only shows under -race, which make test uses.
func TestStreamOutputOfACancelledExec(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	executor := &cancelledExecutor{copied: make(chan struct{})}
	stdout, _, rc, err := streamOutput(ctx, executor)
	<-executor.copied

	if !errors.Is(err, context.Canceled) {
		t.Errorf("error = %v, want %v", err, context.Canceled)
	}
	if rc != 0 {
		t.Errorf("exit code = %d, want 0", rc)
	}
	if !bytes.HasPrefix(stdout, []byte("partial")) {
		t.Errorf("stdout = %q, want the output copied before the exec returned", stdout)
	}
}
