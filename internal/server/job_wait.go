package server

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
)

func waitForTerminal[T interface{ Terminal() bool }](ctx context.Context, wake <-chan struct{}, get func() (T, error)) (T, error) {
	// Periodically refresh the status if event storage is unavailable or delayed.
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	var last T
	for {
		if err := ctx.Err(); err != nil {
			return last, err
		}
		next, err := get()
		if err != nil {
			return last, err
		}
		last = next
		if last.Terminal() {
			return last, nil
		}
		select {
		case <-ctx.Done():
			return last, ctx.Err()
		case <-wake:
		case <-ticker.C:
		}
	}
}

func waitForWorkload[T interface{ Terminal() bool }](ctx context.Context, s server, user api.UserInfo, timeout time.Duration, get func(context.Context) (T, error)) (T, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var wake <-chan struct{}
	if s.db != nil {
		ch, unsubscribe := s.db.SubscribeEvents(user.TenantID)
		defer unsubscribe()
		wake = ch
	}
	return waitForTerminal(ctx, wake, func() (T, error) { return get(ctx) })
}

func (s server) doWaitJob(ctx context.Context, user api.UserInfo, name string, timeout time.Duration) (api.JobInfo, error) {
	uid := api.ExpectedJobUID(ctx)
	job, err := waitForWorkload(ctx, s, user, timeout, func(ctx context.Context) (api.JobInfo, error) {
		job, err := s.doGetJob(api.WithExpectedJobUID(ctx, uid), user, name)
		if err == nil && uid == "" {
			uid = job.UID
		}
		return job, err
	})
	// A deadline with an observation on the table is a result, not a failure, and the caller's
	// own context still rules: only the wait's window deadline clears here.
	if errors.Is(err, context.DeadlineExceeded) && job.Name != "" && ctx.Err() == nil {
		err = nil
	}
	return job, err
}

func workloadWaitTimeout(r *http.Request) (time.Duration, error) {
	seconds, err := strconv.Atoi(r.URL.Query().Get("timeout_seconds"))
	if err != nil {
		seconds = 0
	}
	return api.WorkloadWaitTimeout(seconds)
}

func (s server) jobWait(w http.ResponseWriter, r *http.Request, user api.UserInfo, _ string) error {
	timeout, err := workloadWaitTimeout(r)
	if err != nil {
		return err
	}
	r, release := s.streamRequest(r)
	defer release()
	job, err := s.doWaitJob(api.WithExpectedJobUID(r.Context(), r.URL.Query().Get("uid")), user, r.PathValue("name"), timeout)
	return storageResult(w, http.StatusOK, job, err)
}
