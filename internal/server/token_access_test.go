package server

import (
	"testing"

	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
)

// TestPermitsToken pins the token policy at the pattern level: every entry the whitelist
// admits, and the neighbours that a future route registration must not quietly drag in.
func TestPermitsToken(t *testing.T) {
	for _, tc := range []struct {
		pattern    string
		rest, read bool // admission with a rest and a read:rest token
	}{
		{"GET /api/v1/groups/{id}", true, true},
		{"GET /api/v1/groups/{id}/member-lookup", true, true},
		{"GET /api/v1/storage-classes", true, true},
		{"GET /api/v1/storage-sources", true, true},
		{"GET /api/v1/datasets", true, true},
		{"PUT /api/v1/groups/{id}/default", true, false},
		{"GET /api/v1/secrets", false, false},
		{"PUT /api/v1/groups/{id}/members/{tenant}", true, false},
		{"DELETE /api/v1/groups/{id}/members/{tenant}", true, false},
		{"PATCH /api/v1/secrets/{name}", false, false},
		{"POST /api/v1/storage-sources", false, false},
		{"GET /api/v1/git-credentials", true, true},
		{"POST /api/v1/git-credentials", false, false},
		{"DELETE /api/v1/git-credentials/{host}", false, false},
		{"POST /api/v1/devpods/{name}/exec", true, false},
		{"POST /api/v1/devpods/{name}/sync", true, false},
		{"GET /api/v1/devpods/{name}/exec", false, false},
		{"POST /api/v1/data/presign-upload", true, false},
		{"POST /api/v1/data/presign-download", true, false},
	} {
		if got := permitsTokenREST([]string{api.ScopeREST}, tc.pattern); got != tc.rest {
			t.Errorf("%s with rest = %v, want %v", tc.pattern, got, tc.rest)
		}
		if got := permitsTokenREST([]string{api.ScopeReadREST}, tc.pattern); got != tc.read {
			t.Errorf("%s with read:rest = %v, want %v", tc.pattern, got, tc.read)
		}
	}
	for _, tc := range []struct {
		tool    string
		allowed bool
	}{
		{"set_default_group", true},
		{"list_storage_sources", true},
		{"list_secrets", true},
		{"list_git_credentials", true},
		{"exec_in_devpod", true},
	} {
		if got := permitsTokenMCPTool(tc.tool); got != tc.allowed {
			t.Errorf("tool %s = %v, want %v", tc.tool, got, tc.allowed)
		}
	}
}
