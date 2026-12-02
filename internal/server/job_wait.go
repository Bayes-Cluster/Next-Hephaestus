package server

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
)

func waitForJob(ctx context.Context, wake <-chan struct{}, get func() (api.JobInfo, error)) (api.JobInfo, error) {
	// Periodically refresh the status if event storage is unavailable or delayed.
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	var job api.JobInfo
	for {
		if err := ctx.Err(); err != nil {
			return job, err
		}
		next, err := get()
		if err != nil {
			return job, err
		}
		job = next
		if job.Terminal() {
			return job, nil
		}
		select {
		case <-ctx.Done():
			return job, ctx.Err()
		case <-wake:
		case <-ticker.C:
		}
	}
}

func (s server) doWaitJob(ctx context.Context, user api.UserInfo, name string, timeout time.Duration) (api.JobInfo, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var wake <-chan struct{}
	if s.db != nil {
		ch, unsubscribe := s.db.SubscribeEvents(user.TenantID)
		defer unsubscribe()
		wake = ch
	}
	return waitForJob(ctx, wake, func() (api.JobInfo, error) {
		return s.doGetJob(ctx, user, name)
	})
}

func (s server) jobWait(w http.ResponseWriter, r *http.Request, user api.UserInfo, _ string) error {
	seconds, err := strconv.Atoi(r.URL.Query().Get("timeout_seconds"))
	if err != nil || seconds < 1 || seconds > 25 {
		return invalid("timeout_seconds must be between 1 and 25")
	}
	r, release := s.streamRequest(r)
	defer release()
	job, err := s.doWaitJob(r.Context(), user, r.PathValue("name"), time.Duration(seconds)*time.Second)
	if errors.Is(err, context.DeadlineExceeded) && job.Name != "" && r.Context().Err() == nil {
		err = nil
	}
	return storageResult(w, http.StatusOK, job, err)
}
