package server

import (
	"context"
	"crypto"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/auth"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/k8s"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/store"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	apps "k8s.io/api/apps/v1"
	core "k8s.io/api/core/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

func phase4Store(t *testing.T) *store.Store {
	t.Helper()
	db, err := store.Open(t.Context(), "sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func TestWildcardAppGrant(t *testing.T) {
	for _, scheme := range []string{"https", "http"} {
		t.Run(scheme, func(t *testing.T) { testWildcardAppGrant(t, scheme) })
	}
}

func testWildcardAppGrant(t *testing.T, scheme string) {
	t.Helper()
	db := phase4Store(t)
	identity, err := db.UpsertIdentity(t.Context(), api.UserInfo{Issuer: "issuer", Subject: "user", Username: "alice"}, true, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	value, err := db.NewSession(t.Context(), identity.ID, nil, time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	consoleOrigin := scheme + "://console.example.com"
	cfg := &config.Config{Web: config.Web{PublicURL: consoleOrigin, ProxyWildcardDomain: "*.apps.example.com"}}
	d := &apps.Deployment{ObjectMeta: meta.ObjectMeta{Name: "studio", Namespace: identity.Namespace, Labels: map[string]string{
		"next-hephaestus.io/managed-by": "next-hephaestus", "next-hephaestus.io/kind": "devpod", "next-hephaestus.io/devpod": "studio",
	}}}
	d.Spec.Template.Spec.Containers = []core.Container{{Ports: []core.ContainerPort{{ContainerPort: 8888}}}}
	h := New(cfg, nil, nil, k8s.New(fake.NewSimpleClientset(d), nil, cfg), nil, nil, Options{Store: db})
	session := &http.Cookie{Name: auth.SessionCookie, Value: value}
	open := httptest.NewRequest("GET", consoleOrigin+"/auth/app-redirect?devpod=studio&port=8888&path=%2Flab", nil)
	open.AddCookie(session)
	// An unstarted DevPod still has a valid isolated app origin.
	w := checkRequest(t, h, open, 302, "")
	target, err := url.Parse(w.Header().Get("Location"))
	if err != nil || target.Scheme != scheme || target.Host != "8888--studio--alice.apps.example.com" {
		t.Fatal(target, err)
	}
	other := *target
	other.Host = "8889--studio--alice.apps.example.com"
	checkRequest(t, h, httptest.NewRequest("GET", other.String(), nil), 401, "invalid app session")
	w = checkRequest(t, h, httptest.NewRequest("GET", target.String(), nil), 302, "")
	cookies := w.Result().Cookies()
	if len(cookies) != 1 || cookies[0].Name != auth.AppCookie || cookies[0].Secure != (scheme == "https") ||
		!cookies[0].HttpOnly || cookies[0].MaxAge != 3600 ||
		w.Header().Get("Location") != "/lab" {
		t.Fatalf("unexpected app cookie %v or redirect %q", cookies, w.Header().Get("Location"))
	}
	appOrigin := scheme + "://" + target.Host
	post := func(origin string) *http.Request {
		r := httptest.NewRequest("POST", appOrigin+"/api/kernels", nil)
		r.Header.Set("Origin", origin)
		r.AddCookie(cookies[0])
		return r
	}
	checkRequest(t, h, post(appOrigin), 409, "NOT_READY")
	checkRequest(t, h, post(consoleOrigin), 403, "cross-origin app request denied")
	pathProxy := httptest.NewRequest("GET", consoleOrigin+"/api/v1/devpods/studio/proxy/8888/lab", nil)
	pathProxy.AddCookie(session)
	checkRequest(t, h, pathProxy, 403, "app-redirect")
}

func checkRequest(t *testing.T, h http.Handler, r *http.Request, status int, contains string) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != status || !strings.Contains(w.Body.String(), contains) {
		t.Fatalf("%s %s got %d %s, want %d with %q", r.Method, r.URL.Path, w.Code, w.Body, status, contains)
	}
	return w
}

func TestGovernanceRBACAndWebhook(t *testing.T) {
	ctx := t.Context()
	db := phase4Store(t)
	cfg := &config.Config{Auth: config.Auth{AdminUsernames: []string{"admin"}, DevStaticTokens: map[string]string{"fixture-admin": "admin", "fixture-member": "alice"}},
		Billing: config.Billing{Mode: "prepaid", WebhookSecrets: map[string]string{"fixture": "test-signing-key"}}}
	v, err := auth.NewStaticVerifier(cfg.Auth)
	if err != nil {
		t.Fatal(err)
	}
	h := New(cfg, v, nil, nil, nil, nil, Options{Store: db})
	bear := func(method, path, who, body string) *http.Request {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer fixture-"+who)
		return r
	}
	checkRequest(t, h, bear("GET", "/api/v1/me", "member", ""), 200, `"status":"pending_approval"`)
	checkRequest(t, h, bear("GET", "/api/v1/jobs", "member", ""), 403, "TENANT_PENDING_APPROVAL")
	checkRequest(t, h, bear("GET", "/api/v1/admin/tenants", "member", ""), 403, "FORBIDDEN")
	w := checkRequest(t, h, bear("GET", "/api/v1/admin/tenants", "admin", ""), 200, `"directory_enabled":false`)
	var listing struct{ Tenants []api.AdminTenantInfo }
	if err := json.Unmarshal(w.Body.Bytes(), &listing); err != nil || len(listing.Tenants) != 2 {
		t.Fatal(listing, err)
	}
	id := listing.Tenants[1].ID
	url := "/api/v1/admin/tenants/" + id
	checkRequest(t, h, bear("PATCH", url, "admin", `{"status":"suspended"}`), 200, `"status":"suspended"`)
	checkRequest(t, h, bear("GET", "/api/v1/jobs", "member", ""), 403, "TENANT_SUSPENDED")
	checkRequest(t, h, bear("PATCH", url, "admin", `{"status":"active"}`), 200, `"status":"active"`)
	start := time.Date(2026, time.March, 1, 12, 0, 0, 0, time.UTC)
	if err := db.Meter(ctx, id, api.UsageBucket{WorkloadUID: "pod", BucketStart: start, StorageGiB: 1.25, CostMicros: 100}, true); err != nil {
		t.Fatal(err)
	}
	if err := db.Meter(ctx, id, api.UsageBucket{WorkloadUID: "other", BucketStart: start}, true); err != nil {
		t.Fatal(err)
	}
	usage := "/api/v1/billing/usage?from=" + start.Format(time.RFC3339) + "&to=" + start.Add(time.Minute).Format(time.RFC3339)
	w = checkRequest(t, h, bear("GET", usage, "member", ""), 200, `"storage_gib":1.25`)
	var usageResult struct {
		Buckets []struct {
			StorageGiB *float64 `json:"storage_gib"`
		}
	}
	if err := json.Unmarshal(w.Body.Bytes(), &usageResult); err != nil || len(usageResult.Buckets) != 2 {
		t.Fatalf("usage JSON = %s, %v", w.Body, err)
	}
	quantities := map[float64]bool{}
	for _, b := range usageResult.Buckets {
		if b.StorageGiB == nil {
			t.Fatal("usage bucket is missing storage_gib")
		}
		quantities[*b.StorageGiB] = true
	}
	if !quantities[0] || !quantities[1.25] {
		t.Fatalf("usage quantities = %v", quantities)
	}
	w = checkRequest(t, h, bear("GET", usage+"&format=csv", "member", ""), 200, "storage_gib")
	rows, err := csv.NewReader(w.Body).ReadAll()
	if err != nil || len(rows) != 3 || rows[0][len(rows[0])-1] != "storage_gib" {
		t.Fatalf("usage CSV = %v, %v", rows, err)
	}
	a, b := rows[1][len(rows[0])-1], rows[2][len(rows[0])-1]
	if !(a == "0" && b == "1.25" || a == "1.25" && b == "0") {
		t.Fatalf("CSV storage quantities = %q, %q", a, b)
	}
	checkRequest(t, h, bear("GET", usage+"&aggregate=hourly", "member", ""), 400, "aggregate must be daily")
	day := time.Date(2026, time.April, 2, 0, 0, 0, 0, time.UTC)
	for i, bucket := range []api.UsageBucket{
		{WorkloadUID: "window", BucketStart: day.Add(-2 * time.Minute), CostMicros: 99},
		{WorkloadUID: "window", BucketStart: day.Add(-time.Minute), CostMicros: 1_234_567, VGPUFraction: 1.5},
		{WorkloadUID: "window", BucketStart: day, CostMicros: 1_000_001, VGPUFraction: 0.75},
		{WorkloadUID: "window", BucketStart: day.Add(time.Minute), CostMicros: 99},
	} {
		if err := db.Meter(ctx, id, bucket, false); err != nil {
			t.Fatalf("meter bucket %d: %v", i, err)
		}
	}
	window := "/api/v1/billing/usage?from=2026-04-01T18:59:00-05:00&to=2026-04-01T19:01:00-05:00"
	w = checkRequest(t, h, bear("GET", window+"&aggregate=daily&format=json", "member", ""), 200, `"daily"`)
	type usageDay struct {
		Day      string  `json:"day"`
		Cost     int64   `json:"cost_micros"`
		GPUHours float64 `json:"gpu_hours"`
	}
	var result struct{ Daily []usageDay }
	want := []usageDay{{"2026-04-01T00:00:00Z", 1_234_567, 0.025}, {"2026-04-02T00:00:00Z", 1_000_001, 0.0125}}
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil || !slices.Equal(result.Daily, want) {
		t.Fatalf("daily usage = %s, want %v, decode error = %v", w.Body, want, err)
	}
	checkRequest(t, h, bear("GET", "/api/v1/billing/usage?from=2026-04-03T00:00:00Z&to=2026-04-04T00:00:00Z&aggregate=daily", "member", ""), 200, `"daily":[]`)
	w = checkRequest(t, h, bear("GET", window, "member", ""), 200, `"buckets"`)
	var raw api.BillingUsage
	if err := json.Unmarshal(w.Body.Bytes(), &raw); err != nil || len(raw.Buckets) != 2 {
		t.Fatalf("raw usage = %s, %v", w.Body, err)
	}
	w = checkRequest(t, h, bear("GET", window+"&format=csv", "member", ""), 200, "storage_gib")
	withAggregate := checkRequest(t, h, bear("GET", window+"&format=csv&aggregate=daily", "member", ""), 200, "storage_gib")
	if w.Body.String() != withAggregate.Body.String() || w.Header().Get("Content-Disposition") != `attachment; filename="usage.csv"` {
		t.Fatal("usage CSV contract changed")
	}
	rows, err = csv.NewReader(w.Body).ReadAll()
	if err != nil || len(rows) != 3 ||
		!slices.Equal(rows[0], []string{"id", "workload_uid", "workload_kind", "workload_name", "flavor", "bucket_start", "cpu_millis", "memory_mib", "vgpu_fraction", "cost_micros", "storage_gib"}) ||
		!slices.Equal(rows[1], []string{raw.Buckets[0].ID, "window", "", "", "", "2026-04-02T00:00:00Z", "0", "0", "0.75", "1000001", "0"}) ||
		!slices.Equal(rows[2], []string{raw.Buckets[1].ID, "window", "", "", "", "2026-04-01T23:59:00Z", "0", "0", "1.5", "1234567", "0"}) {
		t.Fatalf("usage CSV = %v, %v", rows, err)
	}
	if _, err := db.AdvanceArrears(ctx, time.Now(), 0); err != nil {
		t.Fatal(err)
	}
	checkRequest(t, h, bear("POST", "/api/v1/jobs", "member", ""), 402, "PAYMENT_REQUIRED")
	body := `{"tenant_id":"` + id + `","external_id":"payment-1","amount_micros":125}`
	pay := func(signature string) *http.Request {
		r := httptest.NewRequest("POST", "/api/v1/billing/webhooks/fixture", strings.NewReader(body))
		r.Header.Set("X-Heph-Signature", signature)
		return r
	}
	checkRequest(t, h, pay("00"), 401, "signature")
	mac := hmac.New(sha256.New, []byte(cfg.Billing.WebhookSecrets["fixture"]))
	mac.Write([]byte(body))
	signature := hex.EncodeToString(mac.Sum(nil))
	for range 2 {
		checkRequest(t, h, pay(signature), 204, "")
	}
	checkRequest(t, h, bear("GET", "/api/v1/billing/summary", "member", ""), 200, `"balance_micros":25`)
	checkRequest(t, h, bear("GET", "/api/v1/billing/ledger?limit=10", "member", ""), 200, `"total":2`)
	checkRequest(t, h, bear("GET", "/api/v1/admin/billing/summary", "admin", ""), 200, `"flavor_rates":[]`)
	checkRequest(t, h, bear("GET", "/api/v1/admin/audit", "admin", ""), 200, `"total":2`)
}

func TestBrowserOAuthAndCSRF(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	var issuer, challenge, nonce string
	var exchange sync.Mutex
	const origin = "https://console.example.com"
	oidc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			_ = json.NewEncoder(w).Encode(map[string]any{"issuer": issuer, "authorization_endpoint": issuer + "/authorize",
				"token_endpoint": issuer + "/token", "jwks_uri": issuer + "/keys", "id_token_signing_alg_values_supported": []string{"RS256"}})
		case "/keys":
			_ = json.NewEncoder(w).Encode(map[string]any{"keys": []any{map[string]any{"kty": "RSA", "kid": "fixture", "n": base64.RawURLEncoding.EncodeToString(key.N.Bytes()), "e": "AQAB"}}})
		case "/token":
			exchange.Lock()
			defer exchange.Unlock()
			if err := r.ParseForm(); err != nil {
				t.Error(err)
				w.WriteHeader(400)
				return
			}
			verifier := sha256.Sum256([]byte(r.Form.Get("code_verifier")))
			if challenge != base64.RawURLEncoding.EncodeToString(verifier[:]) || r.Form.Get("redirect_uri") != origin+"/auth/callback" {
				t.Error("unexpected OAuth redirect or verifier")
				w.WriteHeader(400)
				return
			}
			claims, _ := json.Marshal(map[string]any{"iss": issuer, "sub": "person-1", "aud": "browser", "nonce": nonce,
				"exp": time.Now().Add(time.Minute).Unix(), "preferred_username": "alice", "email": "alice@example.com"})
			raw := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","kid":"fixture"}`)) + "." + base64.RawURLEncoding.EncodeToString(claims)
			hash := sha256.Sum256([]byte(raw))
			signature, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, hash[:])
			if err != nil {
				t.Error(err)
				w.WriteHeader(500)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "fixture-access", "token_type": "Bearer", "id_token": raw + "." + base64.RawURLEncoding.EncodeToString(signature)})
		default:
			http.NotFound(w, r)
		}
	}))
	defer oidc.Close()
	issuer = oidc.URL
	cfg := &config.Config{Auth: config.Auth{IssuerURL: issuer, ClientID: "browser", Audience: "cli", UsernameClaim: "preferred_username", GroupsClaim: "groups"},
		Web: config.Web{PublicURL: origin}}
	v, err := auth.NewVerifier(context.Background(), cfg.Auth)
	if err != nil {
		t.Fatal(err)
	}
	h := New(cfg, v, nil, nil, nil, nil, Options{Store: phase4Store(t)})
	checkRequest(t, h, httptest.NewRequest("GET", "/auth/login?next=%2F%2Foutside.example.com", nil), 400, "relative path")
	next := "/workloads/jobs/training?from=bookmark"
	w := checkRequest(t, h, httptest.NewRequest("GET", "/auth/login?next="+url.QueryEscape(next), nil), 302, "")
	authURL, err := url.Parse(w.Header().Get("Location"))
	if err != nil || authURL.Path != "/authorize" {
		t.Fatal(authURL, err)
	}
	query := authURL.Query()
	exchange.Lock()
	challenge, nonce = query.Get("code_challenge"), query.Get("nonce")
	exchange.Unlock()
	cookies := w.Result().Cookies()
	if challenge == "" || nonce == "" || query.Get("code_challenge_method") != "S256" || len(cookies) != 1 || !cookies[0].HttpOnly {
		t.Fatal("missing PKCE, nonce or login cookie")
	}
	callback := func(state string) *http.Request {
		r := httptest.NewRequest("GET", "/auth/callback?code=fixture&state="+url.QueryEscape(state), nil)
		r.AddCookie(cookies[0])
		return r
	}
	checkRequest(t, h, callback("invalid"), 401, "invalid OAuth")
	w = checkRequest(t, h, callback(query.Get("state")), 302, "")
	var session *http.Cookie
	for _, c := range w.Result().Cookies() {
		if c.Name == auth.SessionCookie {
			session = c
		}
	}
	if session == nil || !session.HttpOnly || !session.Secure || session.SameSite != http.SameSiteLaxMode || w.Header().Get("Location") != next {
		t.Fatal("missing session attributes or redirect")
	}
	browser := func(method, path, from string) *http.Request {
		r := httptest.NewRequest(method, path, nil)
		r.AddCookie(session)
		if from != "" {
			r.Header.Set("Origin", from)
		}
		return r
	}
	checkRequest(t, h, browser("GET", "/api/v1/me", ""), 200, `"email":"alice@example.com"`)
	checkRequest(t, h, browser("POST", "/auth/logout", "https://outside.example.com"), 403, "cross-origin")
	checkRequest(t, h, browser("POST", "/auth/logout", ""), 403, "cross-origin")
	checkRequest(t, h, browser("POST", "/auth/logout", origin), 204, "")
	checkRequest(t, h, browser("GET", "/api/v1/me", ""), 401, "UNAUTHENTICATED")
}
