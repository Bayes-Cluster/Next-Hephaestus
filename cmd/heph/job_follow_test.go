package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/signal"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	heph "github.com/Bayes-Cluster/Next-Hephaestus/internal/client"
)

func TestFollowJobInterrupt(t *testing.T) {
	started := make(chan struct{}, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started <- struct{}{}
		<-r.Context().Done()
	}))
	defer server.Close()
	client, err := heph.NewClient(server.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt)
	defer stop()
	done := make(chan error, 1)
	go func() {
		_, err := followJob(ctx, client, "example", &bytes.Buffer{}, io.Discard)
		done <- err
	}()
	select {
	case <-started:
		process, err := os.FindProcess(os.Getpid())
		if err != nil {
			t.Fatal(err)
		}
		if err := process.Signal(os.Interrupt); err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("expected interrupt cancellation, got %v", err)
	}
}

const testLogTime = "2026-12-02T12:00:00.123456789Z"

func TestFollowJobResumesRepeatedLines(t *testing.T) {
	var reconnected atomic.Bool
	var attempts atomic.Int32
	runFollowTest(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/jobs/example" {
			if reconnected.Load() {
				fmt.Fprint(w, `{"status":"Succeeded","pods":[{"name":"worker","phase":"Succeeded"}]}`)
			} else {
				fmt.Fprint(w, `{"status":"Running","pods":[{"name":"worker","phase":"Running"}]}`)
			}
			return
		}
		q := r.URL.Query()
		w.Header().Set("Content-Type", "text/event-stream")
		if q.Get("follow") == "false" {
			switch got := q.Get("cursor"); got {
			case testLogTime + "/2":
				writeFollowTestRecord(w, "worker", "training", 3)
			case testLogTime + "/3":
			default:
				t.Errorf("final cursor = %q", got)
			}
			fmt.Fprint(w, "event: complete\ndata: {}\n\n")
			return
		}
		if attempts.Add(1) == 1 {
			writeFollowTestRecord(w, "worker", "training", 1)
			writeFollowTestRecord(w, "worker", "training", 2)
			fmt.Fprint(w, "event: error\ndata: {\"line\":\"connection dropped\"}\n\n")
			return
		}
		if q.Get("cursor") != testLogTime+"/2" {
			writeFollowTestRecord(w, "worker", "training", 1)
			writeFollowTestRecord(w, "worker", "training", 2)
		}
		writeFollowTestRecord(w, "worker", "training", 3)
		w.(http.Flusher).Flush()
		reconnected.Store(true)
		<-r.Context().Done()
	}, nil, strings.Repeat("[worker] training\n", 3), "")
}

func TestFollowJobDrainsRetryPodAtCompletion(t *testing.T) {
	var attached atomic.Bool
	runFollowTest(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/jobs/example" {
			if attached.Load() {
				fmt.Fprint(w, `{"status":"Succeeded","pods":[{"name":"first","phase":"Failed"},{"name":"retry","phase":"Succeeded"},{"name":"stalled","phase":"Succeeded"}]}`)
			} else {
				fmt.Fprint(w, `{"status":"Running","pods":[{"name":"first","phase":"Running"}]}`)
			}
			return
		}
		q := r.URL.Query()
		w.Header().Set("Content-Type", "text/event-stream")
		switch {
		case q.Get("pod") == "first" && q.Get("follow") == "true":
			writeFollowTestRecord(w, "first", "first-attempt-exit-17", 1)
			w.(http.Flusher).Flush()
			attached.Store(true)
			<-r.Context().Done()
		case q.Get("pod") == "first":
			if q.Get("cursor") == "" {
				writeFollowTestRecord(w, "first", "first-attempt-exit-17", 1)
			}
			fmt.Fprint(w, "event: complete\ndata: {}\n\n")
		case q.Get("pod") == "retry" && q.Get("follow") == "false":
			if got := q.Get("cursor"); got != "" {
				t.Errorf("retry Pod inherited cursor %q", got)
			}
			writeFollowTestRecord(w, "retry", "second-attempt-clean-checkout", 1)
			fmt.Fprint(w, "event: complete\ndata: {}\n\n")
		default:
			<-r.Context().Done()
		}
	}, nil, "[first] first-attempt-exit-17\n[retry] second-attempt-clean-checkout\n", `pod "stalled" may be incomplete (terminal drain expired)`)
}

func TestFollowJobDrainsDelayedTerminalPods(t *testing.T) {
	var attached, terminal atomic.Bool
	var terminalReads atomic.Int32
	pause := func(ctx context.Context, delay time.Duration) bool {
		select {
		case <-ctx.Done():
			return false
		case <-time.After(delay):
			return true
		}
	}
	tokens := func(ctx context.Context) (string, string, error) {
		if terminal.Load() && !pause(ctx, 3*time.Second) {
			return "", "", ctx.Err()
		}
		return "test-token", "", nil
	}
	runFollowTest(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/jobs/example" {
			if attached.Load() {
				terminal.Store(true)
				fmt.Fprint(w, `{"status":"Succeeded","pods":[{"name":"first","phase":"Failed"},{"name":"retry","phase":"Succeeded"}]}`)
			} else {
				fmt.Fprint(w, `{"status":"Running","pods":[{"name":"first","phase":"Running"}]}`)
			}
			return
		}
		q := r.URL.Query()
		w.Header().Set("Content-Type", "text/event-stream")
		if q.Get("follow") == "true" {
			writeFollowTestRecord(w, "first", "first-attempt-exit-17", 1)
			w.(http.Flusher).Flush()
			attached.Store(true)
			<-r.Context().Done()
			return
		}
		terminalReads.Add(1)
		if !pause(r.Context(), 2600*time.Millisecond) {
			return
		}
		w.(http.Flusher).Flush()
		if !pause(r.Context(), 400*time.Millisecond) {
			return
		}
		switch pod, cursor := q.Get("pod"), q.Get("cursor"); pod {
		case "first":
			if cursor == "" {
				writeFollowTestRecord(w, pod, "first-attempt-exit-17", 1)
			} else if cursor != testLogTime+"/1" {
				t.Errorf("first Pod cursor = %q", cursor)
			}
		case "retry":
			if cursor != "" {
				t.Errorf("retry Pod inherited cursor %q", cursor)
			}
			writeFollowTestRecord(w, pod, "second-attempt-clean-checkout", 1)
		default:
			t.Errorf("unexpected Pod %q", pod)
		}
		fmt.Fprint(w, "event: complete\ndata: {}\n\n")
	}, tokens, "[first] first-attempt-exit-17\n[retry] second-attempt-clean-checkout\n", "")
	if got := terminalReads.Load(); got != 2 {
		t.Errorf("terminal reads = %d, want one per Pod", got)
	}
}

func TestFollowJobTerminalHonorsWaitTimeout(t *testing.T) {
	var drainStarted atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/jobs/example" {
			fmt.Fprint(w, `{"status":"Succeeded","pods":[{"name":"retry","phase":"Succeeded"}]}`)
			return
		}
		drainStarted.Store(true)
		<-r.Context().Done()
	}))
	defer server.Close()
	client, err := heph.NewClient(server.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	job, err := followJob(ctx, client, "example", io.Discard, io.Discard)
	if !errors.Is(err, context.DeadlineExceeded) || job.Status != "Succeeded" || !drainStarted.Load() {
		t.Fatalf("status %q, drain started %t, error %v", job.Status, drainStarted.Load(), err)
	}
}

func writeFollowTestRecord(w io.Writer, pod, line string, occurrence int) {
	fmt.Fprintf(w, "data: {\"pod\":%q,\"line\":%q,\"cursor\":%q}\n\n", pod, line, fmt.Sprintf("%s/%d", testLogTime, occurrence))
}

func runFollowTest(t *testing.T, handler http.HandlerFunc, tokens heph.Tokens, wantOutput, wantWarning string) {
	t.Helper()
	server := httptest.NewServer(handler)
	defer server.Close()
	client, err := heph.NewClient(server.URL, tokens)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	var output, diagnostics bytes.Buffer
	job, err := followJob(ctx, client, "example", &output, &diagnostics)
	gotLines, wantLines := strings.Split(output.String(), "\n"), strings.Split(wantOutput, "\n")
	slices.Sort(gotLines)
	slices.Sort(wantLines)
	warning := diagnostics.String()
	if err != nil || job.Status != "Succeeded" || !slices.Equal(gotLines, wantLines) ||
		(wantWarning == "" && warning != "") || !strings.Contains(warning, wantWarning) {
		t.Fatalf("status %q, logs %q, diagnostics %q, error %v", job.Status, output.String(), diagnostics.String(), err)
	}
}
