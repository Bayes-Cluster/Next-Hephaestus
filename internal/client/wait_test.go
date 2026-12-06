package client

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
)

// waitServer answers a wait request with the next status, holding the window open like a real
// long-poll whenever the state is not terminal, and records the requested window sizes.
func waitServer(t *testing.T, statuses []string, windows *[]string) *httptest.Server {
	t.Helper()
	next := 0
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*windows = append(*windows, r.URL.Query().Get("timeout_seconds"))
		status := "Running"
		if next < len(statuses) {
			status = statuses[next]
		}
		next++
		if status == "Running" || status == "Pending" {
			seconds, _ := strconv.Atoi(r.URL.Query().Get("timeout_seconds"))
			time.Sleep(time.Duration(seconds) * time.Second)
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"name":"demo","uid":"u1","status":"` + status + `"}`))
	}))
}

// The wait window contract: every window request is bounded by its window plus a grace instead
// of the caller's deadline, and the deadline is checked between windows.
func TestWaitWindows(t *testing.T) {
	for _, tc := range []struct {
		name       string
		statuses   []string
		local      time.Duration
		wantWindow []string
		wantErr    bool
	}{
		{name: "terminal at once", statuses: []string{"Succeeded"}, wantWindow: []string{"1"}},
		{
			// A real two-window wait holds the window twice; the fake server answers each
			// window at once and records the requested window sizes instead.
			name:       "two windows",
			statuses:   []string{"Running", "Failed"},
			wantWindow: []string{"1", "1"},
		},
		{
			name:       "deadline between windows",
			statuses:   []string{"Running", "Running"},
			local:      2500 * time.Millisecond,
			wantWindow: []string{"1", "1"},
			wantErr:    true,
		},
		{
			// Under one second left and nothing observed: one last minimum window.
			name:       "final minimum window",
			statuses:   []string{"Running"},
			local:      200 * time.Millisecond,
			wantWindow: []string{"1"},
			wantErr:    true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var windows []string
			server := waitServer(t, tc.statuses, &windows)
			defer server.Close()
			client, err := NewClient(server.URL, nil)
			if err != nil {
				t.Fatal(err)
			}
			ctx := t.Context()
			if tc.local > 0 {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, tc.local)
				defer cancel()
			}
			job, err := waitUntil(ctx, 0, 1, func(ctx context.Context, seconds int, out *api.JobInfo) error {
				return client.jsonTimeout(ctx, http.MethodGet, "/jobs/demo/wait?timeout_seconds="+strconv.Itoa(seconds), nil, out, waitWindowDeadline(seconds))
			}, func(job api.JobInfo) bool { return job.Terminal() })
			if tc.wantErr && !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("err = %v, want context.DeadlineExceeded", err)
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("err = %v", err)
			}
			if job.Status != tc.statuses[len(tc.statuses)-1] {
				t.Fatalf("status = %q", job.Status)
			}
			if !slices.Equal(windows, tc.wantWindow) {
				t.Fatalf("windows = %v, want %v", windows, tc.wantWindow)
			}
		})
	}
}

// WaitJob returns the latest observation and DeadlineExceeded when a local deadline passes,
// and caps each window request at the REST window.
func TestWaitJobWindows(t *testing.T) {
	var windows []string
	server := waitServer(t, []string{"Pending", "Succeeded"}, &windows)
	defer server.Close()
	client, err := NewClient(server.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3600*time.Millisecond)
	defer cancel()
	job, err := client.WaitJob(ctx, "demo", 2)
	if !errors.Is(err, context.DeadlineExceeded) || job.Status != "Pending" {
		t.Fatalf("job=%+v err=%v", job, err)
	}
	if !slices.Equal(windows, []string{"2"}) {
		t.Fatalf("windows = %v, want [2]", windows)
	}

	windows = nil
	job, err = client.WaitJob(t.Context(), "demo", 0)
	if err != nil || job.Status != "Succeeded" {
		t.Fatalf("job=%+v err=%v", job, err)
	}
	if !slices.Equal(windows, []string{"25"}) {
		t.Fatalf("windows = %v, want [25]", windows)
	}
}

// WaitDevPod returns the latest observation when the DevPod never settles, and settles at
// once from the stop reason; an MCP-scale bound is accepted.
func TestWaitDevPodWindows(t *testing.T) {
	stopped := false
	var windows []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		windows = append(windows, r.URL.Query().Get("timeout_seconds"))
		status, reason := "Pending", ""
		if stopped {
			status, reason = "Stopped", "idle"
		}
		if status == "Pending" {
			time.Sleep(2 * time.Second)
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"name":"dev1","uid":"d1","status":"` + status + `","stop_reason":"` + reason + `"}`))
	}))
	defer server.Close()
	client, err := NewClient(server.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 1500*time.Millisecond)
	defer cancel()
	pod, err := client.WaitDevPod(ctx, "dev1", "", 0)
	if !errors.Is(err, context.DeadlineExceeded) || pod.Status != "Pending" {
		t.Fatalf("pod=%+v err=%v", pod, err)
	}
	if !slices.Equal(windows, []string{"2"}) {
		t.Fatalf("windows = %v, want [2]", windows)
	}

	windows = nil
	stopped = true
	pod, err = client.WaitDevPod(t.Context(), "dev1", "", 300)
	if err != nil || pod.Status != "Stopped" || pod.StopReason != "idle" {
		t.Fatalf("pod=%+v err=%v", pod, err)
	}
	if !slices.Equal(windows, []string{"25"}) {
		t.Fatalf("windows = %v, want [25]", windows)
	}
}

// An MCP-scale bound above the REST window is accepted; past it is refused.
func TestWaitDevPodMCPBound(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"name":"dev1","uid":"d1","status":"Running"}`))
	}))
	defer server.Close()
	client, err := NewClient(server.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	pod, err := client.WaitDevPod(t.Context(), "dev1", "", 300)
	if err != nil || pod.Status != "Running" {
		t.Fatalf("pod=%+v err=%v", pod, err)
	}
	if _, err := client.WaitDevPod(t.Context(), "dev1", "", 301); err == nil {
		t.Fatal("301 must be refused")
	}
}

// A refused window keeps the wait alive once an observation exists: the 503 on the second
// window is retried and the terminal answer wins, instead of the wait ending with the 503.
func TestWaitJobRetriesRefusedWindow(t *testing.T) {
	var windows []string
	next := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		windows = append(windows, r.URL.Query().Get("timeout_seconds"))
		next++
		switch next {
		case 1:
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(`{"name":"demo","uid":"u1","status":"Pending"}`))
		case 2:
			// A bodiless gateway 503: refused, not answered.
			w.WriteHeader(http.StatusBadGateway)
		default:
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(`{"name":"demo","uid":"u1","status":"Succeeded"}`))
		}
	}))
	defer server.Close()
	client, err := NewClient(server.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	job, err := client.WaitJob(t.Context(), "demo", 0)
	if err != nil || job.Status != "Succeeded" {
		t.Fatalf("job=%+v err=%v", job, err)
	}
	if len(windows) < 3 {
		t.Fatalf("windows = %v, want the refused window retried", windows)
	}
}

// A window request runs out its own window-plus-grace bound even when the caller's deadline
// lands inside the window: the deadline is checked between windows. A fake server that sleeps
// the full window while the deadline is shorter separates the two.
func TestWaitJobWindowOutlivesDeadline(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seconds, _ := strconv.Atoi(r.URL.Query().Get("timeout_seconds"))
		time.Sleep(time.Duration(seconds) * time.Second)
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"name":"demo","uid":"u1","status":"Running"}`))
	}))
	defer server.Close()
	client, err := NewClient(server.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 1200*time.Millisecond)
	defer cancel()
	job, err := client.WaitJob(ctx, "demo", 0)
	if !errors.Is(err, context.DeadlineExceeded) || job.Status != "Running" {
		t.Fatalf("job=%+v err=%v, want the observation with DeadlineExceeded", job, err)
	}
}
