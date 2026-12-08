package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/auth"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/store"
)

// TestTenantAccessLevels pins the route table's tenant gating: the pending_approval
// reachable set stays exactly as it was (reads of groups, billing, events and job history,
// plus profile and group-default calls), suspension cuts the tenant off everywhere except
// GET /me, and a suspended administrator loses the admin API with everything else.
func TestTenantAccessLevels(t *testing.T) {
	cfg := &config.Config{Auth: config.Auth{AdminUsernames: []string{"admin"},
		DevStaticTokens: map[string]string{"fixture-admin": "admin", "fixture-member": "alice"}}}
	cfg.Tenant.AutoApprove = false
	v, err := auth.NewStaticVerifier(cfg.Auth)
	if err != nil {
		t.Fatal(err)
	}
	db := phase4Store(t)
	h := New(cfg, v, nil, nil, nil, nil, Options{Store: db})
	bear := func(method, path, who, body string) *http.Request {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer fixture-"+who)
		return r
	}
	// First identity resolutions: member stays pending_approval, the admin tenant becomes active.
	checkRequest(t, h, bear(http.MethodGet, "/api/v1/me", "member", ""), http.StatusOK, `"status":"pending_approval"`)
	checkRequest(t, h, bear(http.MethodGet, "/api/v1/me", "admin", ""), http.StatusOK, `"status":"active"`)

	// probe returns the response without asserting, for range-based checks below.
	probe := func(method, path, who, body string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, bear(method, path, who, body))
		return w
	}
	// The pending set: everything a pending tenant reaches today keeps working.
	pendingOK := []struct{ method, path, body string }{
		{http.MethodGet, "/api/v1/events", ""},
		{http.MethodGet, "/api/v1/job-history", ""},
		{http.MethodGet, "/api/v1/job-history/absent", ""},
		{http.MethodGet, "/api/v1/job-history/absent/metrics", ""},
		{http.MethodGet, "/api/v1/groups", ""},
		{http.MethodGet, "/api/v1/billing/summary", ""},
		{http.MethodPut, "/api/v1/groups/lab/default", ""},
		{http.MethodGet, "/api/v1/tokens", ""},
		{http.MethodPost, "/api/v1/tokens", `{"name":"ci","scope":["rest"],"expires_in":3600}`},
	}
	for _, tc := range pendingOK {
		w := probe(tc.method, tc.path, "member", tc.body)
		if w.Code == http.StatusForbidden && strings.Contains(w.Body.String(), "TENANT_") {
			t.Fatalf("%s %s denied a pending tenant: %d %s", tc.method, tc.path, w.Code, w.Body)
		}
	}
	// Catalog reads keep their status check, and nothing outside the pending set opens up.
	pendingDenied := []struct{ method, path, body, code string }{
		{http.MethodGet, "/api/v1/flavors", "", "TENANT_PENDING_APPROVAL"},
		{http.MethodGet, "/api/v1/images", "", "TENANT_PENDING_APPROVAL"},
		{http.MethodGet, "/api/v1/datasets", "", "TENANT_PENDING_APPROVAL"},
		{http.MethodGet, "/api/v1/storage-classes", "", "TENANT_PENDING_APPROVAL"},
		{http.MethodGet, "/api/v1/jobs", "", "TENANT_PENDING_APPROVAL"},
		{http.MethodPost, "/api/v1/jobs", `{}`, "TENANT_PENDING_APPROVAL"},
		{http.MethodGet, "/api/v1/volumes", "", "TENANT_PENDING_APPROVAL"},
		{http.MethodPut, "/api/v1/groups/lab/members/bob", `{"role":"member"}`, "TENANT_PENDING_APPROVAL"},
	}
	for _, tc := range pendingDenied {
		checkRequest(t, h, bear(tc.method, tc.path, "member", tc.body), http.StatusForbidden, tc.code)
	}

	// Suspend the member: bearer calls lose everything except GET /me.
	tenants := "/api/v1/admin/tenants"
	w := checkRequest(t, h, bear(http.MethodGet, tenants, "admin", ""), http.StatusOK, "")
	memberID := tenantID(t, w.Body.String(), "alice")
	adminID := tenantID(t, w.Body.String(), "admin")
	checkRequest(t, h, bear(http.MethodPatch, tenants+"/"+memberID, "admin", `{"status":"suspended"}`), http.StatusOK, `"status":"suspended"`)
	checkRequest(t, h, bear(http.MethodGet, "/api/v1/me", "member", ""), http.StatusOK, `"status":"suspended"`)
	suspendedDenied := []struct{ method, path, body string }{
		{http.MethodGet, "/api/v1/events", ""},
		{http.MethodGet, "/api/v1/events/stream", ""},
		{http.MethodGet, "/api/v1/job-history", ""},
		{http.MethodGet, "/api/v1/job-history/absent/metrics", ""},
		{http.MethodGet, "/api/v1/job-history/absent/files?path=out.bin&download=true", ""},
		{http.MethodGet, "/api/v1/groups", ""},
		{http.MethodPut, "/api/v1/groups/lab/default", ""},
		{http.MethodGet, "/api/v1/billing/summary", ""},
		{http.MethodGet, "/api/v1/billing/ledger", ""},
		{http.MethodGet, "/api/v1/flavors", ""},
		{http.MethodGet, "/api/v1/datasets", ""},
		{http.MethodGet, "/api/v1/jobs", ""},
		{http.MethodGet, "/api/v1/tokens", ""},
		{http.MethodPost, "/api/v1/tokens", `{"name":"ci","scope":["rest"],"expires_in":3600}`},
		{http.MethodGet, "/api/v1/volumes", ""},
		{http.MethodGet, "/api/v1/usage", ""},
	}
	for _, tc := range suspendedDenied {
		checkRequest(t, h, bear(tc.method, tc.path, "member", tc.body), http.StatusForbidden, "TENANT_SUSPENDED")
	}

	// A suspended session is dead on read, so no cookie keeps working either.
	var memberGroups []string
	token, err := db.NewSession(t.Context(), memberID, memberGroups, time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.Session(t.Context(), token); !errors.Is(err, store.ErrTenantSuspended) {
		t.Fatalf("session read for a suspended tenant = %v, want ErrTenantSuspended", err)
	}
	sessionReq := func(path string) *http.Request {
		r := httptest.NewRequest(http.MethodGet, path, nil)
		r.Header.Set("Cookie", auth.SessionCookie+"="+token)
		return r
	}
	checkRequest(t, h, sessionReq("/api/v1/me"), http.StatusUnauthorized, "UNAUTHENTICATED")

	// A suspended administrator loses the admin API with everything else.
	checkRequest(t, h, bear(http.MethodPatch, tenants+"/"+adminID, "admin", `{"status":"suspended"}`), http.StatusOK, `"status":"suspended"`)
	checkRequest(t, h, bear(http.MethodGet, "/api/v1/admin/cluster", "admin", ""), http.StatusForbidden, "TENANT_SUSPENDED")
	checkRequest(t, h, bear(http.MethodGet, "/api/v1/admin/tenants", "admin", ""), http.StatusForbidden, "TENANT_SUSPENDED")
	checkRequest(t, h, bear(http.MethodGet, "/api/v1/me", "admin", ""), http.StatusOK, `"status":"suspended"`)
}

func tenantID(t *testing.T, body, username string) string {
	t.Helper()
	var listing struct {
		Tenants []struct {
			ID       string
			Username string
		}
	}
	if err := json.Unmarshal([]byte(body), &listing); err != nil {
		t.Fatal(err)
	}
	for _, tenant := range listing.Tenants {
		if tenant.Username == username {
			return tenant.ID
		}
	}
	t.Fatalf("%s is missing from the tenant listing", username)
	return ""
}
