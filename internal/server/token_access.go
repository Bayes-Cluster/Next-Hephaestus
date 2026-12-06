package server

import (
	"context"
	"net/http"
	"slices"

	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
)

func (s server) authenticateAPIToken(r *http.Request) (api.APIToken, api.AdminTenantInfo, bool, error) {
	var lookup func(context.Context, string) (api.APIToken, error)
	if s.db != nil {
		lookup = s.db.APIToken
	}
	token, pat, err := s.auth.AuthenticateAPIToken(r, lookup)
	if !pat || err != nil {
		return token, api.AdminTenantInfo{}, pat, err
	}
	tenant, err := s.db.Tenant(r.Context(), token.TenantID)
	return token, tenant, true, err
}

// These patterns are the router's registered method and path pairs. HEAD
// shares its GET pattern. New routes require an explicit policy decision.
func permitsTokenREST(scope []string, pattern string) bool {
	switch pattern {
	case "GET /api/v1/me", "GET /api/v1/groups", "GET /api/v1/groups/{id}",
		"GET /api/v1/groups/{id}/member-lookup",
		"GET /api/v1/storage-classes", "GET /api/v1/storage-sources",
		"GET /api/v1/flavors", "GET /api/v1/images", "GET /api/v1/datasets", "GET /api/v1/quota",
		"GET /api/v1/jobs", "GET /api/v1/jobs/{name}", "GET /api/v1/jobs/{name}/logs",
		"GET /api/v1/jobs/{name}/wait", "GET /api/v1/jobs/{name}/metrics",
		"GET /api/v1/job-history", "GET /api/v1/job-history/{uid}",
		"GET /api/v1/job-history/{uid}/metrics",
		"GET /api/v1/job-history/{uid}/files", "GET /api/v1/artifact-versions/{id}/files",
		"GET /api/v1/workflows", "GET /api/v1/workflows/{name}", "GET /api/v1/workflows/{name}/wait",
		"GET /api/v1/workflows/{name}/logs", "GET /api/v1/devpods", "GET /api/v1/devpods/{name}",
		"GET /api/v1/devpods/{name}/logs", "GET /api/v1/devpods/{name}/metrics", "GET /api/v1/usage",
		"GET /api/v1/volumes", "GET /api/v1/artifacts", "GET /api/v1/artifacts/{id}",
		"GET /api/v1/data", "GET /api/v1/exports", "GET /api/v1/exports/{id}",
		"GET /api/v1/events", "GET /api/v1/billing/summary", "GET /api/v1/billing/ledger", "GET /api/v1/billing/usage":
		return slices.Contains(scope, api.ScopeREST) || slices.Contains(scope, api.ScopeReadREST)
	case "PUT /api/v1/groups/{id}/default", "PUT /api/v1/groups/{id}/members/{tenant}",
		"DELETE /api/v1/groups/{id}/members/{tenant}",
		"POST /api/v1/jobs", "DELETE /api/v1/jobs/{name}",
		"POST /api/v1/workflows", "POST /api/v1/workflows/{name}/terminate", "DELETE /api/v1/workflows/{name}",
		"POST /api/v1/devpods", "PATCH /api/v1/devpods/{name}", "DELETE /api/v1/devpods/{name}",
		"POST /api/v1/devpods/{name}/start", "POST /api/v1/devpods/{name}/stop",
		"POST /api/v1/volumes", "PATCH /api/v1/volumes/{name}", "DELETE /api/v1/volumes/{name}",
		"POST /api/v1/artifacts", "PATCH /api/v1/artifacts/{id}", "DELETE /api/v1/artifacts/{id}",
		"POST /api/v1/artifacts/{id}/versions", "POST /api/v1/artifacts/{id}/publish",
		"POST /api/v1/artifacts/{id}/unpublish",
		"POST /api/v1/artifacts/{id}/versions/{version}/withdraw",
		"DELETE /api/v1/artifacts/{id}/versions/{version}",
		"POST /api/v1/artifacts/{id}/import", "POST /api/v1/job-history/{uid}/artifact",
		"POST /api/v1/artifacts/{id}/uploads", "POST /api/v1/artifacts/{id}/uploads/{upload}",
		"POST /api/v1/artifacts/{id}/retry-recovery",
		"PATCH /api/v1/secrets/{name}",
		"DELETE /api/v1/data", "POST /api/v1/exports", "POST /api/v1/exports/{id}/retry",
		"POST /api/v1/exports/{id}/cancel":
		return slices.Contains(scope, api.ScopeREST)
	default:
		return false
	}
}

func permitsTokenMCPTool(tool string) bool {
	switch tool {
	case "whoami", "list_groups", "set_default_group", "get_quota", "get_billing_summary", "list_events",
		"get_group", "lookup_group_members", "set_group_member", "remove_group_member",
		"list_flavors", "list_images", "list_datasets", "list_storage_sources",
		"submit_job", "list_jobs", "get_job", "wait_for_job", "get_job_metrics", "get_job_logs", "cancel_job",
		"submit_workflow", "list_workflows", "get_workflow", "wait_for_workflow", "get_workflow_logs",
		"cancel_workflow", "delete_workflow",
		"create_devpod", "list_devpods", "get_devpod", "get_devpod_logs", "get_devpod_metrics",
		"update_devpod", "start_devpod", "stop_devpod", "delete_devpod", "get_usage",
		"list_volumes", "list_storage_classes", "create_volume", "resize_volume", "delete_volume",
		"list_artifacts", "create_artifact", "update_artifact", "new_artifact_version",
		"import_artifact", "publish_artifact", "delete_artifact",
		"list_data", "data_usage", "delete_data", "export_data", "retry_export", "list_exports":
		return true
	default:
		return false
	}
}
