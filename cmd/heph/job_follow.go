package main

import (
	"context"
	"fmt"
	"io"
	"sync"
	"sync/atomic"
	"time"

	heph "github.com/Bayes-Cluster/Next-Hephaestus/internal/client"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
)

func followJob(ctx context.Context, c *heph.Client, name string, out, diagnostics io.Writer) (api.JobInfo, error) {
	parent := ctx
	ctx, cancel := context.WithCancel(parent)
	var streams sync.WaitGroup
	var terminal atomic.Bool
	defer func() {
		cancel()
		streams.Wait()
	}()
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	seen := make(map[string]bool)
	var outputMu sync.Mutex
	warn := func(pod, message string) {
		outputMu.Lock()
		defer outputMu.Unlock()
		fmt.Fprintf(diagnostics, "warning: logs for pod %q may be incomplete (%s)\n", pod, message)
	}
	for {
		job, err := c.GetJob(ctx, name)
		if err != nil {
			return job, err
		}
		terminal.Store(job.Terminal())
		for _, pod := range job.Pods {
			switch pod.Phase {
			case "Running", "Succeeded", "Failed":
			default:
				continue
			}
			if seen[pod.Name] {
				continue
			}
			seen[pod.Name] = true
			streams.Add(1)
			go func() {
				defer streams.Done()
				wrote := false
				var writeErr error
				writer := logWriter(func(line []byte) (int, error) {
					outputMu.Lock()
					defer outputMu.Unlock()
					if _, err := fmt.Fprintf(out, "[%s] %s", pod.Name, line); err != nil {
						writeErr = err
						return 0, err
					}
					wrote = true
					return len(line), nil
				})
				const maxAttempts = 4
				for attempt := 1; ; attempt++ {
					err := c.Logs(ctx, name, pod.Name, api.DefaultTailLines, true, writer)
					if ctx.Err() != nil {
						if terminal.Load() && parent.Err() == nil {
							warn(pod.Name, "terminal drain expired")
						}
						return
					}
					if err == nil && terminal.Load() {
						return
					}
					if writeErr != nil {
						warn(pod.Name, writeErr.Error())
						return
					}
					if err == nil {
						err = io.ErrUnexpectedEOF
					}
					if terminal.Load() || attempt == maxAttempts {
						warn(pod.Name, err.Error())
						return
					}
					if wrote {
						warn(pod.Name, "stream interrupted, reconnecting")
						wrote = false
					}
					select {
					case <-ctx.Done():
						if terminal.Load() && parent.Err() == nil {
							warn(pod.Name, "terminal drain expired before reconnect")
						}
						return
					case <-time.After(time.Second):
					}
				}
			}()
		}
		if job.Terminal() {
			drain := time.AfterFunc(2*time.Second, cancel)
			defer drain.Stop()
			streams.Wait()
			return job, parent.Err()
		}
		select {
		case <-ctx.Done():
			return job, ctx.Err()
		case <-tick.C:
		}
	}
}

type logWriter func([]byte) (int, error)

func (w logWriter) Write(p []byte) (int, error) {
	return w(p)
}
