package server

import (
	"context"
	"net/http"
	"slices"

	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
)

func (s server) submitWorkflow(w http.ResponseWriter, r *http.Request, u api.UserInfo, token string) error {
	var req api.SubmitWorkflowRequest
	if err := readRequest(w, r, int64(s.db.EffectiveSettings(r.Context(), s.cfg).Server.MaxPatchBytes)*6+(2<<20), &req); err != nil {
		return err
	}
	var gitUsername string
	if gitToken := r.Header.Get("X-Heph-Git-Token"); gitToken != "" {
		token = gitToken
		gitUsername = r.Header.Get("X-Heph-Git-Username")
	}
	out, err := s.doSubmitWorkflow(r.Context(), u, req, token, gitUsername)
	return storageResult(w, http.StatusCreated, out, err)
}

func (s server) doSubmitWorkflow(ctx context.Context, u api.UserInfo, req api.SubmitWorkflowRequest, token, gitUsername string) (api.WorkflowInfo, error) {
	return submitGroup(ctx, s, u, req.Group, func(ctx context.Context) (api.WorkflowInfo, error) {
		if err := s.tenants.EnsureWorkflowExecutor(ctx, u.Namespace); err != nil {
			return api.WorkflowInfo{}, err
		}
		return mutateTenantStorage(ctx, s, u.Namespace, func() (api.WorkflowInfo, error) {
			return s.jobs.WorkflowService.SubmitWorkflow(ctx, u.Namespace, req, token, gitUsername)
		})
	})
}

func (s server) listWorkflows(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	out, err := s.doListWorkflows(r.Context(), u)
	return storageResult(w, http.StatusOK, out, err)
}

func (s server) doListWorkflows(ctx context.Context, u api.UserInfo) ([]api.WorkflowInfo, error) {
	result, err := s.jobs.WorkflowService.ListWorkflows(ctx, u.Namespace)
	return result, err
}

func (s server) getWorkflow(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	name := r.PathValue("name")
	out, err := s.doGetWorkflow(api.WithExpectedJobUID(r.Context(), r.URL.Query().Get("uid")), u, name)
	return storageResult(w, http.StatusOK, out, err)
}

func (s server) doGetWorkflow(ctx context.Context, u api.UserInfo, name string) (api.WorkflowInfo, error) {
	result, err := s.jobs.WorkflowService.GetWorkflow(ctx, u.Namespace, name)
	if uid := api.ExpectedJobUID(ctx); err == nil && uid != "" && result.UID != uid {
		return api.WorkflowInfo{}, denied("CONFLICT", "Workflow instance changed")
	}
	return result, err
}

func (s server) terminateWorkflow(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	name := r.PathValue("name")
	err := s.doCancelWorkflow(r.Context(), u, name)
	return storageResult(w, http.StatusNoContent, nil, err)
}

func (s server) doCancelWorkflow(ctx context.Context, u api.UserInfo, name string) error {
	if err := s.jobs.WorkflowService.TerminateWorkflow(ctx, u.Namespace, name); err != nil {
		return err
	}
	return nil
}

func (s server) deleteWorkflow(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	name := r.PathValue("name")
	err := s.doDeleteWorkflow(r.Context(), u, name)
	return storageResult(w, http.StatusNoContent, nil, err)
}

func (s server) doDeleteWorkflow(ctx context.Context, u api.UserInfo, name string) error {
	err := s.jobs.WorkflowService.DeleteWorkflow(ctx, u.Namespace, name)
	return err
}

func (s server) workflowLogs(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	follow, tail, err := logOptions(r)
	if err != nil {
		return err
	}
	pods, err := s.workflowLogPods(r.Context(), u, r.PathValue("name"), r.URL.Query().Get("node"))
	if err != nil {
		return err
	}
	return s.writeLogs(w, r, u.Namespace, pods, "main", follow, tail)
}

func (s server) workflowLogPods(ctx context.Context, u api.UserInfo, name, node string) ([]string, error) {
	result, err := s.jobs.WorkflowService.GetWorkflow(ctx, u.Namespace, name)
	if err != nil {
		return nil, err
	}
	var pods []string
	for _, n := range result.Nodes {
		if n.PodName != "" && (node == "" || node == n.ID || node == n.Name || node == n.DisplayName) && !slices.Contains(pods, n.PodName) {
			pods = append(pods, n.PodName)
		}
	}
	if len(pods) == 0 {
		return nil, api.Error{Code: "NOT_FOUND", Message: "no matching workflow node pod"}
	}
	return pods, nil
}
