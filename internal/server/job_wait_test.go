package server

import (
	"context"
	"errors"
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
