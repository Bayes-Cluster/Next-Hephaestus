package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/auth"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
)

func TestTenantPublicApprovalExemption(t *testing.T) {
	cfg := &config.Config{
		Auth: config.Auth{
			AdminUsernames: []string{"admin"},
			DevStaticTokens: map[string]string{
				"fixture-admin": "admin", "fixture-member": "alice",
			},
		},
	}
	cfg.Tenant.AutoApprove = true
	v, err := auth.NewStaticVerifier(cfg.Auth)
	if err != nil {
		t.Fatal(err)
	}
	h := New(cfg, v, nil, nil, nil, nil, Options{Store: phase4Store(t)})
	req := func(method, path, who, body string) *http.Request {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer fixture-"+who)
		return r
	}
	const tenants = "/api/v1/admin/tenants"
	getTenant := func(want bool) string {
		t.Helper()
		w := checkRequest(t, h, req(http.MethodGet, tenants, "admin", ""), http.StatusOK, "")
		var listing struct {
			Tenants []struct {
				ID                   string
				Username             string
				PublicApprovalExempt *bool `json:"public_approval_exempt"`
			}
		}
		if err := json.Unmarshal(w.Body.Bytes(), &listing); err != nil {
			t.Fatal(err)
		}
		for _, tenant := range listing.Tenants {
			if tenant.Username == "alice" {
				if tenant.PublicApprovalExempt == nil || *tenant.PublicApprovalExempt != want {
					t.Fatalf("expected alice with public_approval_exempt=%t, got %s", want, w.Body)
				}
				return tenant.ID
			}
		}
		t.Fatal("alice is missing from tenant listing")
		return ""
	}

	checkRequest(t, h, req(http.MethodGet, "/api/v1/me", "member", ""), http.StatusOK, `"status":"active"`)
	checkRequest(t, h, req(http.MethodGet, tenants, "member", ""), http.StatusForbidden, "FORBIDDEN")
	patch := "/api/v1/admin/storage/settings/tenants/" + getTenant(false)
	checkRequest(t, h, req(http.MethodPatch, patch, "admin", `{"public_approval_exempt":true}`), http.StatusNoContent, "")
	getTenant(true)
	checkRequest(t, h, req(http.MethodPatch, patch, "admin", `{}`), http.StatusBadRequest, "public_approval_exempt is required")
	checkRequest(t, h, req(http.MethodPatch, patch, "member", `{"public_approval_exempt":false}`), http.StatusForbidden, "FORBIDDEN")
	getTenant(true)
	checkRequest(t, h, req(http.MethodPatch, patch, "admin", `{"public_approval_exempt":false}`), http.StatusNoContent, "")
	getTenant(false)
}
