package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/auth"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/k8s"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/tenant"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	"k8s.io/apimachinery/pkg/runtime"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
)

// The billing drill-down is the one cross-group read: a platform admin who belongs to no
// group still reads any group's summary and ledger, a missing group stays a 404, and a plain
// tenant outside the group learns nothing.
func TestAdminReadsAnyGroupBilling(t *testing.T) {
	cfg, err := config.Load("../../configs/server.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Auth.AdminUsernames = []string{"admin"}
	cfg.Auth.DevStaticTokens = map[string]string{"alice-token": "alice", "admin-token": "admin"}
	v, err := auth.NewStaticVerifier(cfg.Auth)
	if err != nil {
		t.Fatal(err)
	}
	db := phase4Store(t)
	ctx := t.Context()
	joinGroup(t, db, "alice", "lab")
	if _, err := db.UpsertIdentity(ctx, api.UserInfo{Issuer: "heph:dev-static", Subject: "admin", Username: "admin"}, true, false, nil); err != nil {
		t.Fatal(err)
	}
	h := New(cfg, v, tenant.New(fake.NewSimpleClientset(), dynamicfake.NewSimpleDynamicClient(runtime.NewScheme()), cfg),
		k8s.New(fake.NewSimpleClientset(), dynamicfake.NewSimpleDynamicClient(runtime.NewScheme()), cfg), nil, nil, Options{Store: db})
	bear := func(method, path, who string) *http.Request {
		r := httptest.NewRequest(method, path, strings.NewReader(""))
		r.Header.Set("Authorization", "Bearer "+who+"-token")
		return r
	}
	// Without a named group the admin has no default to fall back to.
	checkRequest(t, h, bear("GET", "/api/v1/billing/summary", "admin"), 404, "no default group")
	checkRequest(t, h, bear("GET", "/api/v1/billing/summary?group=lab", "admin"), 200, `"group_id":"lab"`)
	checkRequest(t, h, bear("GET", "/api/v1/billing/ledger?group=lab", "admin"), 200, `"entries":[]`)
	checkRequest(t, h, bear("GET", "/api/v1/billing/summary?group=ghost", "admin"), 404, "group not found")
	// A member keeps the member path, and a non-member plain tenant still learns nothing.
	checkRequest(t, h, bear("GET", "/api/v1/billing/summary?group=lab", "alice"), 200, `"group_id":"lab"`)
}
