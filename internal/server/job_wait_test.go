package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	rest "k8s.io/client-go/rest"
)

func TestJobWait(t *testing.T) {
	wake := make(chan struct{}, 1)
	calls := 0
	job, err := waitForTerminal(t.Context(), wake, func() (api.JobInfo, error) {
		calls++
		if calls == 1 {
			wake <- struct{}{}
			return api.JobInfo{Status: "Pending"}, nil
		}
		return api.JobInfo{Status: "Failed"}, nil
	})
	if err != nil || job.Status != "Failed" || calls != 2 {
		t.Fatalf("job=%+v err=%v calls=%d", job, err, calls)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Millisecond)
	defer cancel()
	_, err = waitForTerminal(ctx, nil, func() (api.JobInfo, error) {
		return api.JobInfo{Status: "Pending"}, nil
	})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected deadline, got %v", err)
	}
}

// A client-side read failure does not end the wait: the last observation is answered at the
// deadline, and with nothing observed the deadline answers UNAVAILABLE instead of letting the
// read error surface as INTERNAL.
func TestWaitTerminalSurvivesClientSideReadErrors(t *testing.T) {
	limiterErr := fmt.Errorf("client rate limiter Wait returned an error: rate: Wait(n=1) would exceed context deadline")
	t.Run("observation kept", func(t *testing.T) {
		calls := 0
		// A buffered wake so the limiter error is actually exercised: without a re-read the
		// failing branch would be dead and the test would pass without the fix.
		wake := make(chan struct{}, 1)
		ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
		defer cancel()
		job, err := waitForTerminal(ctx, wake, func() (api.JobInfo, error) {
			calls++
			if calls == 1 {
				wake <- struct{}{}
				return api.JobInfo{Name: "demo", Status: "Pending"}, nil
			}
			return api.JobInfo{}, limiterErr
		})
		if !errors.Is(err, context.DeadlineExceeded) || job.Name != "demo" || job.Status != "Pending" {
			t.Fatalf("job=%+v err=%v, want the observation at the deadline", job, err)
		}
		if calls < 2 {
			t.Fatalf("calls = %d, want a failed re-read after the observation", calls)
		}
	})
	t.Run("nothing observed answers unavailable", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 150*time.Millisecond)
		defer cancel()
		job, err := waitForTerminal(ctx, nil, func() (api.JobInfo, error) {
			return api.JobInfo{}, limiterErr
		})
		var detail api.Error
		if !errors.As(err, &detail) || detail.Code != "UNAVAILABLE" {
			t.Fatalf("err=%v, want UNAVAILABLE", err)
		}
		if job.Name != "" {
			t.Fatalf("job=%+v, want no observation", job)
		}
	})
	t.Run("api answers still end the wait", func(t *testing.T) {
		notFound := api.Error{Code: "NOT_FOUND", Message: "resource not found"}
		job, err := waitForTerminal(t.Context(), nil, func() (api.JobInfo, error) {
			return api.JobInfo{}, notFound
		})
		if !errors.Is(err, notFound) {
			t.Fatalf("err=%v, want the api answer", err)
		}
		_ = job
	})
}

// The limiter refusal is matched by its text because client-go exports no type for it: this
// test drives the installed client-go's real rate limiter into the deadline refusal and pins
// the match, so an upgrade that changes the text breaks this test and not the wait.
func TestClientSideReadPinsLimiterError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	restCfg := &rest.Config{Host: server.URL, QPS: 1, Burst: 1}
	clientset, err := kubernetes.NewForConfig(restCfg)
	if err != nil {
		t.Fatal(err)
	}
	// Burst 1 with QPS 1: the requests after the first wait on the limiter, and a context
	// with a shorter deadline than that wait surfaces the limiter's refusal.
	var lastErr error
	for range 6 {
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
		_, lastErr = clientset.AppsV1().Deployments("x").Get(ctx, "y", meta.GetOptions{})
		cancel()
		if lastErr != nil && strings.Contains(lastErr.Error(), limiterErrorText) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if lastErr == nil || !strings.Contains(lastErr.Error(), limiterErrorText) {
		t.Fatalf("installed client-go's limiter error = %v, want %q in the text", lastErr, limiterErrorText)
	}
	if !clientSideRead(lastErr) {
		t.Fatal("clientSideRead does not recognise the installed client-go limiter error")
	}
}
