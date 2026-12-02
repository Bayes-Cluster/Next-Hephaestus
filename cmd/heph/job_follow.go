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
	liveDone chan struct{}
	cursor   string
	writeErr error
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
	read := func(readCtx context.Context, pod string, reader *podLogReader, follow bool, delay time.Duration) {
		warn := func(message string) {
			outputMu.Lock()
			defer outputMu.Unlock()
			fmt.Fprintf(diagnostics, "warning: logs for pod %q may be incomplete (%s)\n", pod, message)
		}
		emit := func(event api.LogEvent) error {
			outputMu.Lock()
			defer outputMu.Unlock()
			if _, err := fmt.Fprintf(out, "[%s] %s\n", pod, event.Line); err != nil {
				reader.writeErr = err
				return err
			}
			reader.cursor = event.Cursor
			return nil
		}
		const maxAttempts = 4
		for attempt := 1; attempt <= maxAttempts; attempt++ {
			if readCtx.Err() != nil || reader.writeErr != nil {
				break
			}
			err := c.JobLogRecords(readCtx, name, pod, reader.cursor, follow, emit, warn)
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
			return job, err
		}
		if job.Terminal() {
			stopLive()
			for _, pod := range job.Pods {
				if pods[pod.Name] == nil {
					pods[pod.Name] = &podLogReader{}
				}
			}
			for pod, reader := range pods {
				streams.Add(1)
				go func() {
					defer streams.Done()
					if reader.liveDone != nil {
						<-reader.liveDone
					}
					// A completed follow response can still leave terminal records to read.
					drain, cancel := context.WithTimeout(ctx, terminalLogDrainTimeout)
					defer cancel()
					read(drain, pod, reader, false, 250*time.Millisecond)
				}()
			}
			streams.Wait()
			return job, ctx.Err()
		}
		for _, pod := range job.Pods {
			switch pod.Phase {
			case "Running", "Succeeded", "Failed":
			default:
				continue
			}
			if pods[pod.Name] != nil {
				continue
			}
			reader := &podLogReader{liveDone: make(chan struct{})}
			pods[pod.Name] = reader
			streams.Add(1)
			go func() {
				defer streams.Done()
				defer close(reader.liveDone)
				read(live, pod.Name, reader, true, time.Second)
			}()
		}
		select {
		case <-ctx.Done():
			return job, ctx.Err()
		case <-tick.C:
		}
	}
}
