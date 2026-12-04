package client

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
)

func (c *Client) WaitJob(ctx context.Context, name string, timeoutSeconds int) (api.JobInfo, error) {
	if timeoutSeconds > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Duration(timeoutSeconds)*time.Second)
		defer cancel()
	}
	path, err := jobPath(name)
	if err != nil {
		return api.JobInfo{}, err
	}
	for {
		var job api.JobInfo
		if err := c.json(ctx, http.MethodGet, path+"/wait?timeout_seconds=25", nil, &job); err != nil {
			return api.JobInfo{}, fmt.Errorf("waiting for job %q: %w", name, err)
		}
		if job.Terminal() {
			return job, nil
		}
		if api.ExpectedJobUID(ctx) == "" {
			ctx = api.WithExpectedJobUID(ctx, job.UID)
		}
	}
}
