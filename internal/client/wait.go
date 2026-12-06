package client

import (
	"context"
	"errors"
	"io"
	"math"
	"net"
	"net/url"
	"strings"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
)

// waitWindowGrace extends each window request past the window itself so the server can answer
// within its window. The caller's deadline is never attached to a window request; it is checked
// between windows.
const waitWindowGrace = 2 * time.Second

func waitWindowDeadline(seconds int) time.Duration {
	return time.Duration(seconds)*time.Second + waitWindowGrace
}

// withoutDeadline detaches the caller's deadline while keeping its values and its
// cancellation, so a window request can run out its own window-plus-grace bound. Deadline
// expiry does not count as cancellation: it is handled between windows.
func withoutDeadline(ctx context.Context) (context.Context, context.CancelFunc) {
	detached, cancel := context.WithCancel(context.WithoutCancel(ctx))
	stop := context.AfterFunc(ctx, func() {
		if errors.Is(ctx.Err(), context.Canceled) {
			cancel()
		}
	})
	return detached, func() {
		stop()
		cancel()
	}
}

// waitUntil polls a workload wait endpoint in server-bounded windows of at most ceiling
// seconds. A timeoutSeconds of 0 waits until the workload is terminal; a positive one is a
// local deadline checked between windows, alongside the caller's own deadline. Each request is
// bounded by its window plus a grace instead of the deadline, so the server can answer the
// full window. It returns the latest observation, with context.DeadlineExceeded when a
// deadline passed before a terminal state and nothing more can be observed.
func waitUntil[O any](ctx context.Context, timeoutSeconds, ceiling int, window func(ctx context.Context, seconds int, out *O) error, terminal func(O) bool) (O, error) {
	if timeoutSeconds < 0 {
		return *new(O), api.Error{Code: "INVALID_ARGUMENT", Message: "wait timeout must not be negative"}
	}
	deadline, bounded := ctx.Deadline()
	ctx, release := withoutDeadline(ctx)
	defer release()
	if timeoutSeconds > 0 {
		if at := time.Now().Add(time.Duration(timeoutSeconds) * time.Second); !bounded || at.Before(deadline) {
			deadline, bounded = at, true
		}
	}
	var last O
	observed := false
	for {
		if bounded && time.Until(deadline) < time.Second {
			// Under one second left: the smallest window the server accepts, once, when
			// nothing has been observed yet.
			if !observed {
				if err := window(ctx, 1, &last); err != nil {
					return last, err
				}
				observed = true
			}
			if terminal(last) {
				return last, nil
			}
			return last, context.DeadlineExceeded
		}
		seconds := ceiling
		if bounded {
			seconds = min(int(math.Ceil(time.Until(deadline).Seconds())), ceiling)
		}
		if err := window(ctx, seconds, &last); err != nil {
			// A refused window keeps the wait alive once an observation exists — the wait
			// contract is the latest state, not an error: pause briefly before retrying, and
			// answer at the deadline. Without an observation the error surfaces as before.
			if !observed || !waitRetryable(err) {
				return last, err
			}
			if err := sleep(ctx, min(seconds, 2)); err != nil {
				return last, err
			}
			continue
		}
		observed = true
		if terminal(last) {
			return last, nil
		}
	}
}

// waitRetryable reports whether a failed window is the machinery refusing to answer — the
// server's transient codes, a bodiless gateway rejection, or a transport failure — rather
// than its answer about the workload.
func waitRetryable(err error) bool {
	if err == nil {
		return false
	}
	var detail api.Error
	if errors.As(err, &detail) {
		switch detail.Code {
		case "UNAVAILABLE", "BAD_GATEWAY", "NOT_READY":
			return true
		}
		return false
	}
	// responseError's plain text for a gateway rejection without an error body.
	message := err.Error()
	if strings.Contains(message, "HTTP 502 ") || strings.Contains(message, "HTTP 503 ") {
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

// sleep waits a window's length, unless the caller cancels first.
func sleep(ctx context.Context, seconds int) error {
	timer := time.NewTimer(time.Duration(seconds) * time.Second)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
