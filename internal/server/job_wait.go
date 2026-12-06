package server

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
)

// clientSideRead reports whether a read error came from the client's own machinery — the
// Kubernetes client's rate limiter, a request timeout, a transport failure — rather than being
// the API server's answer about the object. The wait contract treats the former as "no fresh
// read this round": the last observation is kept and answered at the deadline, while an
// API-server answer (not found, conflict, the instance changed) ends the wait as before.
func clientSideRead(err error) bool {
	if err == nil {
		return false
	}
	var detail api.Error
	if errors.As(err, &detail) {
		// A coded answer, including NOT_FOUND and CONFLICT, is the API server's own.
		return false
	}
	if errors.Is(err, context.Canceled) {
		// The caller (or the drain) went away: that is not a failed read, and the raw error
		// keeps today's answer.
		return false
	}
	if strings.Contains(err.Error(), "client rate limiter Wait returned an error") {
		return true
	}
	var opErr *net.OpError
	if errors.As(err, &opErr) {
		return true
	}
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		return true
	}
	return errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)
}

func waitForTerminal[T interface{ Terminal() bool }](ctx context.Context, wake <-chan struct{}, get func() (T, error)) (T, error) {
	// Periodically refresh the status if event storage is unavailable or delayed.
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	var last T
	observed := false
	var clientErr error
	// atDeadline answers the deadline, or UNAVAILABLE when nothing was ever observed because
	// every read failed for a client-side reason — a client can retry that.
	atDeadline := func() error {
		if !observed && clientErr != nil {
			return denied("UNAVAILABLE", "the workload could not be read while waiting: "+clientErr.Error())
		}
		return ctx.Err()
	}
	for {
		if err := ctx.Err(); err != nil {
			return last, atDeadline()
		}
		next, err := get()
		if err != nil {
			if clientSideRead(err) {
				// No fresh read this round: keep the last observation and let the deadline
				// or the next tick answer.
				clientErr = err
			} else {
				return last, err
			}
		} else {
			observed = true
			clientErr = nil
			last = next
			if last.Terminal() {
				return last, nil
			}
		}
		select {
		case <-ctx.Done():
			return last, atDeadline()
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
