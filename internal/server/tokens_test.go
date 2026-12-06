package server

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/auth"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/k8s"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/store"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/tenant"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	"k8s.io/apimachinery/pkg/runtime"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
)

const tokensPath = "/api/v1/tokens"

func TestAPITokenAuthorization(t *testing.T) {
	s := newTokenRig(t)
	reader := s.issue(t, "admin", `{"name":"reader","scope":["read:rest"],"expires_in":3600}`)
	writer := s.issue(t, "admin", `{"name":"writer","scope":["rest"],"expires_in":3600}`)
	mcp := s.issue(t, "admin", `{"name":"agent","scope":["mcp"],"expires_in":3600}`)
	s.call(t, reader.Token, "GET", "/api/v1/me", "", 200, "admin")
	s.call(t, reader.Token, "HEAD", "/api/v1/me", "", 200, "")
	s.call(t, reader.Token, "POST", "/api/v1/jobs", "", 403, "FORBIDDEN")
	s.call(t, reader.Token, "GET", "/api/v1/admin/audit", "", 403, "FORBIDDEN")
	s.call(t, reader.Token, "GET", tokensPath, "", 403, "FORBIDDEN")
	s.call(t, reader.Token, "GET", "/api/v1/devpods/demo/exec", "", 403, "FORBIDDEN")
	s.call(t, reader.Token, "POST", "/mcp", "", 403, "FORBIDDEN")
	s.call(t, mcp.Token, "GET", "/api/v1/me", "", 403, "FORBIDDEN")
	// The group default, the storage catalog and member management sit within the scopes, in
	// read or write form; the secrets vault stays out of both. Member management answers to the
	// group's administrator role in the store, so a scope pass alone authorizes nothing.
	joinGroup(t, s.db, "admin", "lab")
	s.call(t, writer.Token, "PUT", "/api/v1/groups/lab/default", "", 204, "")
	s.call(t, reader.Token, "PUT", "/api/v1/groups/lab/default", "", 403, "FORBIDDEN")
	for _, token := range []string{writer.Token, reader.Token} {
		s.call(t, token, "GET", "/api/v1/groups/lab", "", 200, "lab")
		s.call(t, token, "GET", "/api/v1/storage-classes", "", 200, "")
		s.call(t, token, "GET", "/api/v1/storage-sources", "", 200, "")
		// Datasets were always within both scopes; they guard the loop against a scope
		// regression that denies everything instead of one branch.
		s.call(t, token, "GET", "/api/v1/datasets", "", 200, "")
	}
	// Member management is within the rest scope now: the platform-administrator caller adds a
	// member through it, while the read scope still cannot.
	var bob api.UserInfo
	if err := json.Unmarshal(s.call(t, "fixture-bob", "GET", "/api/v1/me", "", 200, "bob").Body.Bytes(), &bob); err != nil {
		t.Fatal(err)
	}
	s.call(t, writer.Token, "PUT", "/api/v1/groups/lab/members/"+bob.ID, `{"role":"member"}`, 204, "")
	s.call(t, reader.Token, "PUT", "/api/v1/groups/lab/members/"+bob.ID, `{"role":"admin"}`, 403, "FORBIDDEN")
	s.call(t, writer.Token, "GET", "/api/v1/secrets", "", 403, "FORBIDDEN")
	var user api.UserInfo
	if err := json.Unmarshal(s.call(t, reader.Token, "GET", "/api/v1/me", "", 200, "").Body.Bytes(), &user); err != nil {
		t.Fatal(err)
	}
	status := "suspended"
	if _, err := s.db.Patch(t.Context(), user.ID, api.TenantPatch{Status: &status}, "admin"); err != nil {
		t.Fatal(err)
	}
	s.call(t, reader.Token, "GET", "/api/v1/me", "", 403, "TENANT_SUSPENDED")
	s.call(t, mcp.Token, "POST", "/mcp", "", 403, "TENANT_SUSPENDED")
	status = "active"
	if _, err := s.db.Patch(t.Context(), user.ID, api.TenantPatch{Status: &status}, "admin"); err != nil {
		t.Fatal(err)
	}
	s.call(t, "fixture-admin", "DELETE", tokensPath+"/"+reader.ID, "", 204, "")
	s.call(t, reader.Token, "GET", "/api/v1/me", "", 401, "UNAUTHENTICATED")
	cookie, err := s.db.NewSession(t.Context(), user.ID, nil, time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("GET", "/api/v1/me", nil)
	req.AddCookie(&http.Cookie{Name: auth.SessionCookie, Value: cookie})
	checkRequest(t, s.handler, req, 200, "admin")
	req = req.Clone(t.Context())
	req.Header.Set("Authorization", "Bearer "+reader.Token)
	checkRequest(t, s.handler, req, 401, "UNAUTHENTICATED")
	s.call(t, "fixture-admin", "DELETE", tokensPath+"/"+mcp.ID, "", 204, "")
	s.call(t, mcp.Token, "POST", "/mcp", "", 401, "UNAUTHENTICATED")
}

// tokenRig serves the token routes against a database file a test can reach, to age a token.
type tokenRig struct {
	handler  http.Handler
	cfg      *config.Config
	verifier *auth.Verifier
	db       *store.Store
	raw      *sql.DB
}

func newTokenRig(t *testing.T) tokenRig {
	t.Helper()
	cfg, err := config.Load("../../configs/server.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Auth = config.Auth{AdminUsernames: []string{"admin"}, DevStaticTokens: map[string]string{
		"fixture-admin": "admin", "fixture-alice": "alice", "fixture-bob": "bob",
	}}
	cfg.Tenant.AutoApprove = true
	// Session requests stay same-origin against the request host, as in a build without a
	// configured public URL.
	cfg.Web.PublicURL = ""
	v, err := auth.NewStaticVerifier(cfg.Auth)
	if err != nil {
		t.Fatal(err)
	}
	dsn := filepath.Join(t.TempDir(), "tokens.db")
	db, err := store.Open(t.Context(), "sqlite", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	raw, err := sql.Open("sqlite", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = raw.Close() })
	// Token routes read and write the store alone, while the storage catalog routes run
	// compute onboarding, so a fake cluster backs the tenant reconciler for those.
	client := fake.NewSimpleClientset()
	dyn := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme())
	return tokenRig{handler: New(cfg, v, tenant.New(client, dyn, cfg), k8s.New(client, dyn, cfg), nil, nil, Options{Store: db}), cfg: cfg, verifier: v, db: db, raw: raw}
}

// call sends a request as the given bearer and checks its status and body.
func (s tokenRig) call(t *testing.T, bearer, method, path, body string, status int, contains string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	if bearer != "" {
		r.Header.Set("Authorization", "Bearer "+bearer)
	}
	w := httptest.NewRecorder()
	s.handler.ServeHTTP(w, r)
	if w.Code != status || !strings.Contains(w.Body.String(), contains) {
		t.Fatalf("%s %s got %d %s, want %d with %q", method, path, w.Code, w.Body, status, contains)
	}
	return w
}

// issue creates a token through the API for a development token user.
func (s tokenRig) issue(t *testing.T, who, body string) api.CreatedAPIToken {
	t.Helper()
	w := s.call(t, "fixture-"+who, http.MethodPost, tokensPath, body, http.StatusCreated, "")
	var created api.CreatedAPIToken
	if err := json.Unmarshal(w.Body.Bytes(), &created); err != nil || len(created.Token) != 48 || created.ID == "" {
		t.Fatalf("created token = %+v, %v", created, err)
	}
	return created
}

// leaked reports whether a text carries a token or the hash stored for it.
func leaked(text string, tokens ...api.CreatedAPIToken) bool {
	for _, token := range tokens {
		if strings.Contains(text, token.Token) || strings.Contains(text, auth.APITokenHash(token.Token)) {
			return true
		}
	}
	return false
}

func TestAPITokenManagement(t *testing.T) {
	s := newTokenRig(t)
	alice := joinGroup(t, s.db, "alice", "lab")
	joinGroup(t, s.db, "bob", "other")
	const invalid, forbidden, missing, noContent = http.StatusBadRequest, http.StatusForbidden, http.StatusNotFound, http.StatusNoContent

	// The token routes take a session or a bearer token, and the store.
	s.call(t, "", http.MethodGet, tokensPath, "", http.StatusUnauthorized, "UNAUTHENTICATED")
	s.call(t, "", http.MethodPost, tokensPath, `{}`, http.StatusUnauthorized, "UNAUTHENTICATED")
	bare := httptest.NewRequest(http.MethodGet, tokensPath, nil)
	bare.Header.Set("Authorization", "Bearer fixture-alice")
	checkRequest(t, New(s.cfg, s.verifier, nil, nil, nil, nil), bare, http.StatusServiceUnavailable, "UNAVAILABLE")

	// A token has a name, a scope from a fixed vocabulary and a bounded lifetime. No field
	// lets a request name the tenant the token belongs to.
	for _, body := range []string{
		`{"scope":["rest"],"expires_in":3600}`,
		`{"name":" \t ","scope":["rest"],"expires_in":3600}`,
		`{"name":"La\u0000b","scope":["rest"],"expires_in":3600}`,
		`{"name":"` + strings.Repeat("n", 81) + `","scope":["rest"],"expires_in":3600}`,
		`{"name":"ci","expires_in":3600}`,
		`{"name":"ci","scope":[],"expires_in":3600}`,
		`{"name":"ci","scope":["admin"],"expires_in":3600}`,
		`{"name":"ci","scope":["rest","rest"],"expires_in":3600}`,
		`{"name":"ci","scope":"rest","expires_in":3600}`,
		`{"name":"ci","scope":["rest"]}`,
		`{"name":"ci","scope":["rest"],"expires_in":0}`,
		`{"name":"ci","scope":["rest"],"expires_in":59}`,
		`{"name":"ci","scope":["rest"],"expires_in":31536001}`,
		`{"name":"ci","scope":["rest"],"expires_in":9223372036854775807}`,
		`{"name":"ci","scope":["rest"],"expires_in":60,"tenant_id":"bob"}`,
	} {
		s.call(t, "fixture-alice", http.MethodPost, tokensPath, body, invalid, "INVALID_ARGUMENT")
	}
	s.call(t, "fixture-alice", http.MethodGet, tokensPath, "", http.StatusOK, `[]`)

	// The creation response carries the token, once. Its times are whole seconds, as stored.
	before := time.Now().Truncate(time.Second)
	w := s.call(t, "fixture-alice", http.MethodPost, tokensPath, `{"name":"  CI  ","scope":["rest","mcp"],"expires_in":3600}`, http.StatusCreated, "")
	if w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("Cache-Control = %q", w.Header().Get("Cache-Control"))
	}
	var fields map[string]json.RawMessage
	var ci api.CreatedAPIToken
	if err := json.Unmarshal(w.Body.Bytes(), &fields); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(w.Body.Bytes(), &ci); err != nil {
		t.Fatal(err)
	}
	var keys []string
	for key := range fields {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	if !slices.Equal(keys, []string{"created_at", "expires_at", "id", "name", "scope", "token"}) {
		t.Fatalf("creation response has the fields %v", keys)
	}
	if ci.Name != "CI" || !slices.Equal(ci.Scope, []string{"rest", "mcp"}) || !strings.HasPrefix(ci.Token, "heph_") ||
		ci.CreatedAt.Before(before) || ci.ExpiresAt.Before(before.Add(time.Hour)) || ci.ExpiresAt.After(time.Now().Add(time.Hour+time.Second)) {
		t.Fatalf("created token = %+v", ci)
	}
	// Both bounds of the lifetime are accepted, and no two tokens come out alike.
	reader := s.issue(t, "alice", `{"name":"reader","scope":["read:rest"],"expires_in":60}`)
	agent := s.issue(t, "alice", `{"name":"agent","scope":["mcp"],"expires_in":31536000}`)
	spare := s.issue(t, "alice", `{"name":"spare","scope":["read:rest","mcp"],"expires_in":86400}`)
	bobs := s.issue(t, "bob", `{"name":"bob ci","scope":["rest"],"expires_in":60}`)
	if spare.Token == ci.Token || spare.ID == ci.ID {
		t.Fatal("two tokens came out alike")
	}

	// A tenant lists its own live tokens as records alone: no token, no hash, no other tenant's.
	listing := s.call(t, "fixture-alice", http.MethodGet, tokensPath, "", http.StatusOK, "")
	var records []api.APIToken
	if err := json.Unmarshal(listing.Body.Bytes(), &records); err != nil || len(records) != 4 {
		t.Fatalf("tokens of alice = %s, %v", listing.Body, err)
	}
	ids := []string{}
	for _, record := range records {
		ids = append(ids, record.ID)
		if record.Name == "" || len(record.Scope) == 0 || record.ExpiresAt.IsZero() || record.CreatedAt.IsZero() {
			t.Fatalf("token record = %+v", record)
		}
	}
	want := []string{ci.ID, reader.ID, agent.ID, spare.ID}
	slices.Sort(ids)
	slices.Sort(want)
	if !slices.Equal(ids, want) {
		t.Fatalf("tokens of alice = %v, want %v", ids, want)
	}
	if leaked(listing.Body.String(), ci, reader, agent, spare) || strings.Contains(listing.Body.String(), `"token"`) {
		t.Fatalf("the listing carries a token: %s", listing.Body)
	}
	s.call(t, "fixture-bob", http.MethodGet, tokensPath, "", http.StatusOK, `[{"id":"`+bobs.ID+`","name":"bob ci","scope":["rest"]`)
	s.call(t, "fixture-admin", http.MethodGet, tokensPath, "", http.StatusOK, `[]`)

	// Only the token's tenant revokes it. Another tenant and an administrator read it as missing.
	for _, who := range []string{"bob", "admin"} {
		s.call(t, "fixture-"+who, http.MethodDelete, tokensPath+"/"+spare.ID, "", missing, "NOT_FOUND")
	}
	s.call(t, "fixture-alice", http.MethodGet, tokensPath, "", http.StatusOK, `"id":"`+spare.ID+`"`)

	// A browser session manages its tokens behind the same-origin rule.
	session, err := s.db.NewSession(t.Context(), alice.ID, nil, time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	browser := func(method, path, origin string, status int, contains string) {
		t.Helper()
		r := httptest.NewRequest(method, path, nil)
		r.AddCookie(&http.Cookie{Name: auth.SessionCookie, Value: session})
		r.Header.Set("Origin", origin)
		checkRequest(t, s.handler, r, status, contains)
	}
	browser(http.MethodGet, tokensPath, "", http.StatusOK, `"name":"spare"`)
	browser(http.MethodDelete, tokensPath+"/"+spare.ID, "https://outside.example.com", forbidden, "cross-origin")
	s.call(t, "fixture-alice", http.MethodGet, tokensPath, "", http.StatusOK, `"id":"`+spare.ID+`"`)
	browser(http.MethodDelete, tokensPath+"/"+spare.ID, "http://example.com", noContent, "")

	// A revoked token leaves the list and cannot be revoked again. So does an expired one,
	// which no one needs to revoke at all.
	s.call(t, "fixture-alice", http.MethodDelete, tokensPath+"/"+agent.ID, "", noContent, "")
	s.call(t, "fixture-alice", http.MethodDelete, tokensPath+"/"+agent.ID, "", missing, "NOT_FOUND")
	s.call(t, "fixture-alice", http.MethodDelete, tokensPath+"/"+agent.ID+"x", "", missing, "NOT_FOUND")
	if _, err := s.raw.ExecContext(t.Context(), "UPDATE api_tokens SET expires_at=? WHERE id=?", time.Now().Add(-time.Second).Unix(), reader.ID); err != nil {
		t.Fatal(err)
	}
	s.call(t, "fixture-bob", http.MethodDelete, tokensPath+"/"+reader.ID, "", missing, "NOT_FOUND")
	listing = s.call(t, "fixture-alice", http.MethodGet, tokensPath, "", http.StatusOK, "")
	if records = nil; json.Unmarshal(listing.Body.Bytes(), &records) != nil || len(records) != 1 || records[0].ID != ci.ID {
		t.Fatalf("tokens of alice afterwards = %s", listing.Body)
	}

	// Issuing and revoking are audited by token ID, name and scope: never by the token or its hash.
	every := []api.CreatedAPIToken{ci, reader, agent, spare, bobs}
	w = s.call(t, "fixture-admin", http.MethodGet, "/api/v1/admin/audit?q=token.", "", http.StatusOK, "")
	if leaked(w.Body.String(), every...) {
		t.Fatalf("the audit log carries a token: %s", w.Body)
	}
	var page struct {
		Entries []api.AuditEntry
		Total   int
	}
	if err := json.Unmarshal(w.Body.Bytes(), &page); err != nil {
		t.Fatal(err)
	}
	type entry struct{ Actor, Action, Target, Detail string }
	audit := map[entry]bool{}
	for _, e := range page.Entries {
		audit[entry{e.Actor, e.Action, e.Target, e.Detail}] = true
	}
	// record returns one audit entry by its action and target.
	record := func(action, target string) entry {
		for e := range audit {
			if e.Action == action && e.Target == target {
				return e
			}
		}
		return entry{}
	}
	if page.Total != 7 {
		t.Fatalf("audit holds %d entries: %v", page.Total, audit)
	}
	if got := record("token.create", ci.ID); got.Actor != "alice" || got.Detail != `{"id":"`+ci.ID+`","name":"CI","scope":["rest","mcp"],"expires_at":"`+
		ci.ExpiresAt.Format(time.RFC3339)+`","created_at":"`+ci.CreatedAt.Format(time.RFC3339)+`"}` {
		t.Fatalf("creation of the CI token = %+v", got)
	}
	if got := record("token.create", bobs.ID); got.Actor != "bob" || !strings.HasPrefix(got.Detail, `{"id":"`+bobs.ID+`","name":"bob ci","scope":["rest"],`) {
		t.Fatalf("creation of Bob's token = %+v", got)
	}
	for _, id := range []string{spare.ID, agent.ID} {
		if got := record("token.revoke", id); got.Actor != "alice" || got.Detail != "{}" {
			t.Fatalf("revocation of %s = %+v", id, got)
		}
	}
	s.call(t, "fixture-admin", http.MethodGet, "/api/v1/admin/audit?q=heph_", "", http.StatusOK, `"total":0`)

	s.call(t, ci.Token, http.MethodGet, "/api/v1/me", "", http.StatusOK, "alice")
}
