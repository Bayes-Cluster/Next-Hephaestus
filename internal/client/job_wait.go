package client

import (
	"context"
	"net/http"
	"strconv"

	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
)

// WaitJob waits until the job is terminal. A timeoutSeconds of 0 waits until terminal; a
// positive one is a local deadline checked between windows, each of which is a REST wait of at
// most api.MaxWorkloadWaitSeconds bounded by the window plus a grace.
func (c *Client) WaitJob(ctx context.Context, name string, timeoutSeconds int) (api.JobInfo, error) {
	path, err := jobPath(name)
	if err != nil {
		return api.JobInfo{}, err
	}
	// The request context carries the UID pinning but not the caller's deadline: the deadline
	// is checked between windows, and each window runs out its own window-plus-grace bound.
	requestCtx, release := withoutDeadline(ctx)
	defer release()
	requestCtx = api.WithExpectedJobUID(requestCtx, api.ExpectedJobUID(ctx))
	return waitUntil(ctx, timeoutSeconds, api.MaxWorkloadWaitSeconds, func(ctx context.Context, seconds int, out *api.JobInfo) error {
		err := c.jsonTimeout(requestCtx, http.MethodGet, path+"/wait?timeout_seconds="+strconv.Itoa(seconds), nil, out, waitWindowDeadline(seconds))
		if err == nil && api.ExpectedJobUID(requestCtx) == "" && out.UID != "" {
			requestCtx = api.WithExpectedJobUID(requestCtx, out.UID)
		}
		return err
	}, func(job api.JobInfo) bool { return job.Terminal() })
}
