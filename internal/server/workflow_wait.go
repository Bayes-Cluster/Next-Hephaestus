package server

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
)

func (s server) doWaitWorkflow(ctx context.Context, user api.UserInfo, name string, timeout time.Duration) (api.WorkflowInfo, error) {
	return waitForWorkload(ctx, s, user, timeout, func(ctx context.Context) (api.WorkflowInfo, error) {
		return s.doGetWorkflow(ctx, user, name)
	})
}

func (s server) workflowWait(w http.ResponseWriter, r *http.Request, user api.UserInfo, _ string) error {
	timeout, err := workloadWaitTimeout(r)
	if err != nil {
		return err
	}
	r, release := s.streamRequest(r)
	defer release()
	workflow, err := s.doWaitWorkflow(r.Context(), user, r.PathValue("name"), timeout)
	if errors.Is(err, context.DeadlineExceeded) && workflow.Name != "" && r.Context().Err() == nil {
		err = nil
	}
	return storageResult(w, http.StatusOK, workflow, err)
}
