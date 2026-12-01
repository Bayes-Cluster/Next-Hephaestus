package server

import (
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/proxy"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	"net/http"
	"slices"
)

func (s server) submitWorkflow(w http.ResponseWriter, r *http.Request, u api.UserInfo, token string) error {
	var req api.SubmitWorkflowRequest
	if err := readRequest(w, r, int64(s.db.EffectiveSettings(r.Context(), s.cfg).Server.MaxPatchBytes)*6+(2<<20), &req); err != nil {
		return err
	}
	if err := s.tenants.EnsureWorkflowExecutor(r.Context(), u.Namespace); err != nil {
		return err
	}
	var gitUsername string
	if gitToken := r.Header.Get("X-Heph-Git-Token"); gitToken != "" {
		token = gitToken
		gitUsername = r.Header.Get("X-Heph-Git-Username")
	}
	result, err := mutateTenantStorage(r.Context(), s, u.Namespace, func() (api.WorkflowInfo, error) {
		return s.jobs.WorkflowService.SubmitWorkflow(r.Context(), u.Namespace, u.Groups, req, token, gitUsername)
	})
	if err == nil {
		write(w, http.StatusCreated, result)
	}
	return err
}

func (s server) listWorkflows(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	result, err := s.jobs.WorkflowService.ListWorkflows(r.Context(), u.Namespace)
	if err == nil {
		write(w, http.StatusOK, result)
	}
	return err
}

func (s server) getWorkflow(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	result, err := s.jobs.WorkflowService.GetWorkflow(r.Context(), u.Namespace, r.PathValue("name"))
	if err == nil {
		write(w, http.StatusOK, result)
	}
	return err
}

func (s server) terminateWorkflow(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	if err := s.jobs.WorkflowService.TerminateWorkflow(r.Context(), u.Namespace, r.PathValue("name")); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (s server) deleteWorkflow(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	err := s.jobs.WorkflowService.DeleteWorkflow(r.Context(), u.Namespace, r.PathValue("name"))
	if err == nil {
		w.WriteHeader(http.StatusNoContent)
	}
	return err
}

func (s server) workflowLogs(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	follow, tail, err := logOptions(r)
	if err != nil {
		return err
	}
	result, err := s.jobs.WorkflowService.GetWorkflow(r.Context(), u.Namespace, r.PathValue("name"))
	if err != nil {
		return err
	}
	node := r.URL.Query().Get("node")
	var pods []string
	for _, n := range result.Nodes {
		if n.PodName != "" && (node == "" || node == n.ID || node == n.Name || node == n.DisplayName) && !slices.Contains(pods, n.PodName) {
			pods = append(pods, n.PodName)
		}
	}
	if len(pods) == 0 {
		return api.Error{Code: "NOT_FOUND", Message: "no matching workflow node pod"}
	}
	return proxy.WriteContainer(w, r, s.logs, u.Namespace, pods, "main", follow, tail)
}
