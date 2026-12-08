package server

import (
	"context"
	"net/http"
	"slices"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/mcp"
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
		"GET /api/v1/storage-classes", "GET /api/v1/storage-sources", "GET /api/v1/git-credentials",
		"GET /api/v1/flavors", "GET /api/v1/images", "GET /api/v1/datasets", "GET /api/v1/quota",
		"GET /api/v1/jobs", "GET /api/v1/jobs/{name}", "GET /api/v1/jobs/{name}/logs",
		"GET /api/v1/jobs/{name}/wait", "GET /api/v1/jobs/{name}/metrics",
		"GET /api/v1/job-history", "GET /api/v1/job-history/{uid}",
		"GET /api/v1/job-history/{uid}/metrics",
		"GET /api/v1/job-history/{uid}/files", "GET /api/v1/artifact-versions/{id}/files",
		"GET /api/v1/workflows", "GET /api/v1/workflows/{name}", "GET /api/v1/workflows/{name}/wait",
		"GET /api/v1/workflows/{name}/logs", "GET /api/v1/devpods", "GET /api/v1/devpods/{name}",
		"GET /api/v1/devpods/{name}/wait", "GET /api/v1/devpods/{name}/logs", "GET /api/v1/devpods/{name}/metrics", "GET /api/v1/usage",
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
		"POST /api/v1/devpods/{name}/exec", "POST /api/v1/devpods/{name}/sync",
		"POST /api/v1/git-credentials", "DELETE /api/v1/git-credentials/{host}",
		"POST /api/v1/data/presign-upload", "POST /api/v1/data/presign-download",
		"POST /api/v1/volumes", "PATCH /api/v1/volumes/{name}", "DELETE /api/v1/volumes/{name}",
		"POST /api/v1/artifacts", "PATCH /api/v1/artifacts/{id}", "DELETE /api/v1/artifacts/{id}",
		"POST /api/v1/artifacts/{id}/versions", "POST /api/v1/artifacts/{id}/publish",
		"POST /api/v1/artifacts/{id}/unpublish",
		"POST /api/v1/artifacts/{id}/versions/{version}/withdraw",
		"DELETE /api/v1/artifacts/{id}/versions/{version}",
		"POST /api/v1/artifacts/{id}/import", "POST /api/v1/job-history/{uid}/artifact",
		"POST /api/v1/artifacts/{id}/uploads", "POST /api/v1/artifacts/{id}/uploads/{upload}",
		"POST /api/v1/artifacts/{id}/retry-recovery",
		"DELETE /api/v1/data", "POST /api/v1/exports", "POST /api/v1/exports/{id}/retry",
		"POST /api/v1/exports/{id}/cancel":
		return slices.Contains(scope, api.ScopeREST)
	default:
		return false
	}
}

// permitsTokenMCPTool is the tool table's admission column: every registered tool carries a
// row. The interactive shell (GET exec) and the app proxy stay out of API tokens, while the
// non-interactive argv exec, secret listing and presigning are admitted by deliberate policy
// (a reversal of the earlier user-only rule). Admission is per tool and scope-independent,
// matching the REST route policies.
func permitsTokenMCPTool(tool string) bool {
	return mcp.TokenAdmitted(tool)
}
