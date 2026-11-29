package proxy

import (
	"bytes"
	"context"
	"errors"
	"sync"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	"k8s.io/client-go/tools/remotecommand"
	utilexec "k8s.io/client-go/util/exec"
)

func CaptureExec(ctx context.Context, timeout time.Duration, limit int, run func(context.Context, remotecommand.StreamOptions) error) (api.DevPodExecResult, error) {
	begin := time.Now()
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	stdout, stderr := limitedOutput{limit: limit}, limitedOutput{limit: limit}
	err := run(ctx, remotecommand.StreamOptions{Stdout: &stdout, Stderr: &stderr})
	output, outTruncated := stdout.snapshot()
	errorOutput, errTruncated := stderr.snapshot()
	result := api.DevPodExecResult{Stdout: output, Stderr: errorOutput,
		Truncated: outTruncated || errTruncated, DurationMS: time.Since(begin).Milliseconds()}
	var exit utilexec.ExitError
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		result.ExitCode, result.TimedOut = -1, true
	case err == nil:
	case errors.As(err, &exit) && exit.Exited():
		result.ExitCode = exit.ExitStatus()
	default:
		return result, err
	}
	return result, nil
}

type limitedOutput struct {
	mu        sync.Mutex
	buf       bytes.Buffer
	limit     int
	truncated bool
}

func (w *limitedOutput) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	n := min(len(p), w.limit-w.buf.Len())
	_, _ = w.buf.Write(p[:n])
	w.truncated = w.truncated || n < len(p)
	return len(p), nil
}

func (w *limitedOutput) snapshot() (string, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.String(), w.truncated
}
