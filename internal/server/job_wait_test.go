package server

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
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
		ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
		defer cancel()
		job, err := waitForTerminal(ctx, nil, func() (api.JobInfo, error) {
			calls++
			if calls == 1 {
				return api.JobInfo{Name: "demo", Status: "Pending"}, nil
			}
			return api.JobInfo{}, limiterErr
		})
		if !errors.Is(err, context.DeadlineExceeded) || job.Name != "demo" || job.Status != "Pending" {
			t.Fatalf("job=%+v err=%v, want the observation at the deadline", job, err)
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
