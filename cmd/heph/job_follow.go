package main

import (
	"context"
	"fmt"
	"io"
	"sync"
	"time"

	heph "github.com/Bayes-Cluster/Next-Hephaestus/internal/client"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
)

const terminalLogDrainTimeout = 15 * time.Second

type podLogReader struct {
	pod       api.PodStatusInfo
	liveDone  chan struct{}
	cursor    string
	writeErr  error
	delivered int
}

func followJob(ctx context.Context, c *heph.Client, name string, out, diagnostics io.Writer) (api.JobInfo, error) {
	live, stopLive := context.WithCancel(ctx)
	var streams sync.WaitGroup
	defer func() {
		stopLive()
		streams.Wait()
	}()
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	pods := make(map[string]*podLogReader)
	var outputMu sync.Mutex
	read := func(readCtx context.Context, reader *podLogReader, follow bool, delay time.Duration) {
		pod := reader.pod
		warn := func(message string) {
			outputMu.Lock()
			defer outputMu.Unlock()
			fmt.Fprintf(diagnostics, "warning: logs for pod %q may be incomplete (%s)\n", pod.Name, message)
		}
		emit := func(event api.LogEvent) error {
			outputMu.Lock()
			defer outputMu.Unlock()
			if _, err := fmt.Fprintf(out, "[%s] %s\n", pod.Name, event.Line); err != nil {
				reader.writeErr = err
				return err
			}
			reader.cursor = event.Cursor
			reader.delivered++
			return nil
		}
		const maxAttempts = 4
		for attempt := 1; attempt <= maxAttempts; attempt++ {
			if readCtx.Err() != nil || reader.writeErr != nil {
				break
			}
			reader.delivered = 0
			err := c.JobLogRecords(readCtx, name, pod, reader.cursor, follow, emit, warn)
			if reader.delivered > 0 {
				// The stream worked before it dropped: a follow over a proxy that times out
				// idle connections gets a fresh budget instead of dying after four drops.
				attempt = 0
			}
			switch {
			case reader.writeErr != nil:
				warn(reader.writeErr.Error())
				return
			case err == nil:
				return
			case readCtx.Err() != nil:
				continue
			case attempt == maxAttempts:
				warn(err.Error())
				return
			}
			select {
			case <-readCtx.Done():
			case <-time.After(delay):
			}
		}
		if !follow && readCtx.Err() != nil && ctx.Err() == nil {
			warn("terminal drain expired")
		}
	}

	for {
		job, err := c.GetJob(ctx, name)
		if err != nil {
			// A poll the machinery refused to answer rides out on the next tick; the
			// workload's own answers, and the caller leaving, end the follow.
			if !heph.IsTransient(err) || ctx.Err() != nil {
				return job, err
			}
		} else if job.Terminal() {
			stopLive()
			for _, pod := range job.Pods {
				key := podLogKey(pod)
				if pods[key] == nil {
					pods[key] = &podLogReader{pod: pod}
				}
			}
			for _, reader := range pods {
				streams.Add(1)
				go func() {
					defer streams.Done()
					if reader.liveDone != nil {
						<-reader.liveDone
					}
					// A completed follow response can still leave terminal records to read.
					drain, cancel := context.WithTimeout(ctx, terminalLogDrainTimeout)
					defer cancel()
					read(drain, reader, false, 250*time.Millisecond)
				}()
			}
			streams.Wait()
			return job, ctx.Err()
		} else {
			for _, pod := range job.Pods {
				switch pod.Phase {
				case "Running", "Succeeded", "Failed":
				default:
					continue
				}
				key := podLogKey(pod)
				if pods[key] != nil {
					continue
				}
				reader := &podLogReader{pod: pod, liveDone: make(chan struct{})}
				pods[key] = reader
				streams.Add(1)
				go func() {
					defer streams.Done()
					defer close(reader.liveDone)
					read(live, reader, true, time.Second)
				}()
			}
		}
		select {
		case <-ctx.Done():
			return job, ctx.Err()
		case <-tick.C:
		}
	}
}

func podLogKey(pod api.PodStatusInfo) string {
	if pod.UID != "" {
		return "uid:" + pod.UID
	}
	return "name:" + pod.Name
}
