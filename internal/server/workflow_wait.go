package server

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
)

func (s server) doWaitWorkflow(ctx context.Context, user api.UserInfo, name, expectedUID string, timeout time.Duration) (api.WorkflowInfo, error) {
	workflow, err := waitForWorkload(ctx, s, user, timeout, func(ctx context.Context) (api.WorkflowInfo, error) {
		workflow, err := s.doGetWorkflow(api.WithExpectedJobUID(ctx, expectedUID), user, name)
		if err == nil && expectedUID == "" {
			// The first observation pins the run: a same-name rebuild can no longer hijack
			// the wait the way it would if only the name were followed.
			expectedUID = workflow.UID
		}
		return workflow, err
	})
	if errors.Is(err, context.DeadlineExceeded) && workflow.Name != "" && ctx.Err() == nil {
		err = nil
	}
	return workflow, err
}

func (s server) workflowWait(w http.ResponseWriter, r *http.Request, user api.UserInfo, _ string) error {
	timeout, err := workloadWaitTimeout(r)
	if err != nil {
		return err
	}
	r, release := s.streamRequest(r)
	defer release()
	workflow, err := s.doWaitWorkflow(r.Context(), user, r.PathValue("name"), r.URL.Query().Get("uid"), timeout)
	return storageResult(w, http.StatusOK, workflow, err)
}
