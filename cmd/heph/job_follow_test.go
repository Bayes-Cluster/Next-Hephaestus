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

func TestFollowJobKeepsOtherPodFollowing(t *testing.T) {
	var finishedFollows, finishedDrains, pollsAfterFinish atomic.Int32
	var workerLogged atomic.Bool
	continueWorker := make(chan struct{})
	runFollowTest(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/jobs/example" {
			phase, status, workerPhase := "Running", "Running", "Running"
			if workerLogged.Load() {
				status, workerPhase = "Succeeded", "Succeeded"
			}
			if finishedFollows.Load() > 0 {
				phase = "Succeeded"
				// Keep the job running across live retry intervals after the first Pod exits.
				if pollsAfterFinish.Add(1) == 3 {
					close(continueWorker)
				}
			}
			fmt.Fprintf(w, `{"status":%q,"pods":[{"name":"finished","phase":%q},{"name":"worker","phase":%q}]}`, status, phase, workerPhase)
			return
		}
		q := r.URL.Query()
		w.Header().Set("Content-Type", "text/event-stream")
		if q.Get("pod") == "finished" {
			if q.Get("follow") == "true" {
				if finishedFollows.Add(1) == 1 {
					writeFollowTestRecord(w, "finished", "finished early", 1)
				}
			} else {
				finishedDrains.Add(1)
				if got := q.Get("cursor"); got != testLogTime+"/1" {
					t.Errorf("finished Pod drain cursor = %q", got)
				}
				writeFollowTestRecord(w, "finished", "tail after live EOF", 2)
			}
			fmt.Fprint(w, "event: complete\ndata: {}\n\n")
			return
		}
		if q.Get("follow") == "false" {
			if q.Get("cursor") != testLogTime+"/1" {
				t.Errorf("worker drain cursor = %q", q.Get("cursor"))
			}
			writeFollowTestRecord(w, "worker", "drained at completion", 2)
			fmt.Fprint(w, "event: complete\ndata: {}\n\n")
			return
		}
		w.(http.Flusher).Flush()
		select {
		case <-continueWorker:
		case <-r.Context().Done():
			return
		}
		writeFollowTestRecord(w, "worker", "still running", 1)
		w.(http.Flusher).Flush()
		workerLogged.Store(true)
		<-r.Context().Done()
	}, nil, "[finished] finished early\n[finished] tail after live EOF\n[worker] still running\n[worker] drained at completion\n", "")
	if got := finishedFollows.Load(); got != 1 {
		t.Errorf("finished Pod follow connections = %d, want 1", got)
	}
	if got := finishedDrains.Load(); got != 1 {
		t.Errorf("finished Pod drain connections = %d, want 1", got)
	}
}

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
			w.Header().Set("Content-Length", "4096")
			writeFollowTestRecord(w, "worker", "training", 1)
			writeFollowTestRecord(w, "worker", "training", 2)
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
	var attempts atomic.Int32
	runFollowTest(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/jobs/example" {
			if attached.Load() {
				fmt.Fprint(w, `{"status":"Succeeded","pods":[{"name":"worker","uid":"retry","phase":"Succeeded"},{"name":"stalled","phase":"Succeeded"}]}`)
			} else {
				fmt.Fprint(w, `{"status":"Running","pods":[{"name":"worker","uid":"first","phase":"Running"}]}`)
			}
			return
		}
		q := r.URL.Query()
		w.Header().Set("Content-Type", "text/event-stream")
		switch {
		case q.Get("pod_uid") == "first" && q.Get("follow") == "true":
			if attempts.Add(1) == 1 {
				w.Header().Set("Content-Length", "4096")
				writeFollowTestRecord(w, "worker/first", "first-attempt-exit-17", 1)
				return
			}
			if got := q.Get("cursor"); got != testLogTime+"/1" {
				t.Errorf("first Pod reconnect cursor = %q", got)
			}
			w.(http.Flusher).Flush()
			attached.Store(true)
			<-r.Context().Done()
		case q.Get("pod_uid") == "first":
			if q.Get("cursor") != testLogTime+"/1" {
				t.Errorf("first Pod drain cursor = %q", q.Get("cursor"))
			}
			writeFollowTestRecord(w, "worker/first", "first-attempt-archived-tail", 2)
			fmt.Fprint(w, "event: complete\ndata: {}\n\n")
		case q.Get("pod_uid") == "retry" && q.Get("follow") == "false":
			if got := q.Get("cursor"); got != "" {
				t.Errorf("retry Pod inherited cursor %q", got)
			}
			writeFollowTestRecord(w, "worker/retry", "second-attempt-clean-checkout", 1)
			fmt.Fprint(w, "event: complete\ndata: {}\n\n")
		case q.Get("pod") == "stalled":
			<-r.Context().Done()
		default:
			http.Error(w, "records require one Pod UID", http.StatusBadRequest)
		}
	}, nil, "[worker] first-attempt-exit-17\n[worker] first-attempt-archived-tail\n[worker] second-attempt-clean-checkout\n", `pod "stalled" may be incomplete (terminal drain expired)`)
	if got := attempts.Load(); got != 2 {
		t.Errorf("first Pod live connections = %d, want 2", got)
	}
}

type followTestWriter func([]byte) (int, error)

func (write followTestWriter) Write(p []byte) (int, error) { return write(p) }

func TestFollowJobWarnsAfterRetryExhaustion(t *testing.T) {
	var attempts, polls atomic.Int32
	warned := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/jobs/example" {
			if polls.Add(1) == 1 {
				fmt.Fprint(w, `{"status":"Running","pods":[{"name":"worker","phase":"Running"}]}`)
				return
			}
			select {
			case <-warned:
				fmt.Fprint(w, `{"status":"Succeeded","pods":[{"name":"worker","phase":"Succeeded"}]}`)
			case <-r.Context().Done():
			}
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		if r.URL.Query().Get("follow") == "true" {
			attempts.Add(1)
			w.Header().Set("Content-Length", "4096")
			return
		}
		fmt.Fprint(w, "event: complete\ndata: {}\n\n")
	}))
	defer server.Close()
	client, err := heph.NewClient(server.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	diagnostics := followTestWriter(func(p []byte) (int, error) {
		if got := string(p); got != "warning: logs for pod \"worker\" may be incomplete (unexpected EOF)\n" {
			t.Errorf("diagnostics = %q", got)
		}
		close(warned)
		return len(p), nil
	})
	job, err := followJob(ctx, client, "example", io.Discard, diagnostics)
	if got := attempts.Load(); got != 4 || err != nil || job.Status != "Succeeded" {
		t.Fatalf("live connections = %d, status = %q, error = %v", got, job.Status, err)
	}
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

// A live stream that delivers records before a proxy drops it earns a fresh retry budget:
// hours of output survive any number of idle-connection drops, while four consecutive
// no-output failures still end the read (TestFollowJobWarnsAfterRetryExhaustion).
func TestFollowJobSurvivesDeliveredStreamDrops(t *testing.T) {
	var drops atomic.Int32
	const totalDrops = 6
	var want strings.Builder
	for n := 1; n <= totalDrops; n++ {
		fmt.Fprintf(&want, "[worker] line-%d\n", n)
	}
	want.WriteString("[worker] drained at completion\n")
	runFollowTest(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/jobs/example" {
			if drops.Load() >= totalDrops {
				fmt.Fprint(w, `{"status":"Succeeded","pods":[{"name":"worker","phase":"Succeeded"}]}`)
			} else {
				fmt.Fprint(w, `{"status":"Running","pods":[{"name":"worker","phase":"Running"}]}`)
			}
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		if r.URL.Query().Get("follow") == "false" {
			writeFollowTestRecord(w, "worker", "drained at completion", 1)
			fmt.Fprint(w, "event: complete\ndata: {}\n\n")
			return
		}
		n := drops.Add(1)
		if n <= totalDrops {
			w.Header().Set("Content-Length", "4096")
			writeFollowTestRecord(w, "worker", fmt.Sprintf("line-%d", n), 1)
			return
		}
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}, nil, want.String(), "")
}

// A poll of the job that the machinery refused to answer — a gateway 502 without an API
// error body — rides out on the next tick instead of ending the follow.
func TestFollowJobRidesOutTransientJobPolls(t *testing.T) {
	var polls atomic.Int32
	runFollowTest(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/jobs/example" {
			if polls.Add(1) <= 2 {
				w.Header().Set("Content-Type", "text/plain")
				w.WriteHeader(http.StatusBadGateway)
				fmt.Fprint(w, "502 Bad Gateway")
				return
			}
			fmt.Fprint(w, `{"status":"Succeeded","pods":[]}`)
			return
		}
		t.Errorf("unexpected records request %s", r.URL)
	}, nil, "", "")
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
