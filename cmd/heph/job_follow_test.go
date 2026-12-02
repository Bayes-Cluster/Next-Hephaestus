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

func TestFollowJob(t *testing.T) {
	var reads atomic.Int32
	var attached atomic.Bool
	var attempts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/jobs/example":
			w.Header().Set("Content-Type", "application/json")
			switch {
			case reads.Add(1) == 1:
				fmt.Fprint(w, `{"name":"example","status":"Pending","pods":[]}`)
			case attached.Load():
				fmt.Fprint(w, `{"name":"example","status":"Succeeded","pods":[{"name":"worker","phase":"Succeeded"},{"name":"missing","phase":"Succeeded"}]}`)
			default:
				fmt.Fprint(w, `{"name":"example","status":"Running","pods":[{"name":"worker","phase":"Running"}]}`)
			}
		case "/api/v1/jobs/example/logs":
			if r.URL.Query().Get("pod") == "missing" {
				<-r.Context().Done()
				return
			}
			if r.URL.Query().Get("pod") != "worker" || r.URL.Query().Get("follow") != "true" {
				t.Errorf("unexpected log request %s", r.URL)
			}
			switch attempts.Add(1) {
			case 1:
				http.Error(w, "temporarily unavailable", http.StatusServiceUnavailable)
				return
			case 2:
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprint(w, "data: {\"line\":\"first\"}\n\nevent: error\ndata: {\"line\":\"connection dropped\"}\n\n")
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "data: {\"pod\":\"worker\",\"line\":\"training\"}\n\n")
			w.(http.Flusher).Flush()
			attached.Store(true)
			<-r.Context().Done()
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	client, err := heph.NewClient(server.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 7*time.Second)
	defer cancel()
	var output, diagnostics bytes.Buffer
	job, err := followJob(ctx, client, "example", &output, &diagnostics)
	if err != nil || job.Status != "Succeeded" || output.String() != "[worker] first\n[worker] training\n" || attempts.Load() != 3 ||
		!strings.Contains(diagnostics.String(), "missing") || !strings.Contains(diagnostics.String(), "worker") {
		t.Fatalf("status %q, logs %q, diagnostics %q, error %v", job.Status, output.String(), diagnostics.String(), err)
	}
}
