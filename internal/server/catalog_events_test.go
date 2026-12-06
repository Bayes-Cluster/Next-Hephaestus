package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/auth"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/tenant"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	"k8s.io/apimachinery/pkg/runtime"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
)

func TestCatalogAdminCRUD(t *testing.T) {
	db := phase4Store(t)
	u, err := db.UpsertIdentity(t.Context(), api.UserInfo{Issuer: "issuer", Subject: "1", Username: "alice"}, true, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	session, err := db.NewSession(t.Context(), u.ID, nil, time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load("../../configs/server.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Datasets = nil
	cfg.Web.PublicURL = "http://example.com"
	tenants := tenant.New(fake.NewSimpleClientset(), dynamicfake.NewSimpleDynamicClient(runtime.NewScheme()), cfg)
	h := New(cfg, nil, tenants, nil, nil, nil, Options{Store: db})
	req := func(method, url, body string) *http.Request {
		r := httptest.NewRequest(method, url, strings.NewReader(body))
		r.AddCookie(&http.Cookie{Name: auth.SessionCookie, Value: session})
		r.Header.Set("Origin", "http://example.com")
		return r
	}
	checkRequest(t, h, req("GET", "/api/v1/admin/catalog", ""), 200, `"images":[]`)
	checkRequest(t, h, req("POST", "/api/v1/admin/images", `{"name":"studio","image":"alpine:3"}`), 201, "studio")
	checkRequest(t, h, req("GET", "/api/v1/images", ""), 200, "alpine:3")
	checkRequest(t, h, req("PUT", "/api/v1/admin/images/studio", `{"image":"alpine:edge"}`), 200, "alpine:edge")
	checkRequest(t, h, req("GET", "/api/v1/images", ""), 200, "alpine:edge")
	checkRequest(t, h, req("DELETE", "/api/v1/admin/images/studio", ""), 204, "")
	checkRequest(t, h, req("GET", "/api/v1/images", ""), 200, "[]")
	checkRequest(t, h, req("POST", "/api/v1/admin/flavors", `{"name":"small","cpu":"1","memory":"1Gi","supported_kinds":["job"],"hourly_rate_micros":600}`), 201, "small")
	checkRequest(t, h, req("GET", "/api/v1/flavors", ""), 200, `"hourly_rate_micros":600`)
	checkRequest(t, h, req("PUT", "/api/v1/admin/flavors/small", `{"cpu":"2","memory":"1Gi","supported_kinds":["job"],"hourly_rate_micros":1200}`), 200, "1200")
	checkRequest(t, h, req("PUT", "/api/v1/admin/billing/rates", `{"currency":"USD","cpu_core_hour_micros":1800}`), 200, `"version":3`)
	w := checkRequest(t, h, req("GET", "/api/v1/admin/billing/rates", ""), 200, `"history"`)
	var rates struct {
		Current api.RateCardVersion
		History []api.RateCardVersion
	}
	if err := json.Unmarshal(w.Body.Bytes(), &rates); err != nil || len(rates.History) != 3 || rates.Current.Version != 3 ||
		rates.History[2].FlavorRates["small"] == nil || *rates.History[2].FlavorRates["small"] != 600 {
		t.Fatalf("version history = %+v, %v", rates, err)
	}
	// The cluster keeps at least one flavor: the fixture grows by one before the deletion.
	checkRequest(t, h, req("POST", "/api/v1/admin/flavors", `{"name":"large","cpu":"4","memory":"8Gi","supported_kinds":["job"],"hourly_rate_micros":2400}`), 201, "large")
	checkRequest(t, h, req("DELETE", "/api/v1/admin/flavors/small", ""), 204, "")
	checkRequest(t, h, req("GET", "/api/v1/flavors", ""), 200, `"name":"large"`)
	wrongOrigin := req("PUT", "/api/v1/admin/billing/rates", `{"currency":"USD"}`)
	wrongOrigin.Header.Set("Origin", "https://other.example")
	checkRequest(t, h, wrongOrigin, 403, "cross-origin")
	other, err := db.UpsertIdentity(t.Context(), api.UserInfo{Issuer: "issuer", Subject: "2", Username: "bob"}, true, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	otherSession, err := db.NewSession(t.Context(), other.ID, nil, time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	notAdmin := httptest.NewRequest("GET", "/api/v1/admin/catalog", nil)
	notAdmin.AddCookie(&http.Cookie{Name: auth.SessionCookie, Value: otherSession})
	checkRequest(t, h, notAdmin, 403, "administrator role required")
}

func TestPlatformEventsAreTenantScopedAndResume(t *testing.T) {
	db := phase4Store(t)
	identity := func(username string) string {
		t.Helper()
		tnt, err := db.UpsertIdentity(t.Context(), api.UserInfo{Issuer: "issuer", Subject: username, Username: username}, true, false, nil)
		if err != nil {
			t.Fatal(err)
		}
		return tnt.ID
	}
	alice, bob := identity("alice"), identity("bob")
	session, err := db.NewSession(t.Context(), alice, nil, time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range []struct{ tenant, key, name string }{
		{alice, "first", "alice-first"}, {bob, "secret", "bob-private"}, {alice, "last", "alice-last"}, {alice, "first", "duplicate"},
	} {
		if err := db.RecordEvent(t.Context(), e.tenant, e.key, api.PlatformEvent{Kind: "job.succeeded", Severity: "info", ResourceName: e.name}); err != nil {
			t.Fatal(err)
		}
	}
	h := New(&config.Config{}, nil, nil, nil, nil, nil, Options{Store: db})
	req := func(path string) *http.Request {
		r := httptest.NewRequest("GET", path, nil)
		r.AddCookie(&http.Cookie{Name: auth.SessionCookie, Value: session})
		return r
	}
	list := checkRequest(t, h, req("/api/v1/events"), 200, "alice-first")
	var events []api.PlatformEvent
	if err := json.Unmarshal(list.Body.Bytes(), &events); err != nil || len(events) != 2 || events[0].ID != 1 || events[1].ID != 3 {
		t.Fatalf("tenant events = %v, %v", events, err)
	}
	checkRequest(t, h, req("/api/v1/events?after=3"), 200, "[]")
	checkRequest(t, h, req("/api/v1/events?after=1&limit=1"), 200, "alice-last")
	for _, tc := range []struct{ query, lastID string }{{"?after=1", ""}, {"?after=0", "1"}, {"?tail=1&after=1", ""}, {"?tail=1&after=3", "1"}} {
		r := req("/api/v1/events/stream" + tc.query)
		r.Header.Set("Last-Event-ID", tc.lastID)
		ctx, cancel := context.WithCancel(t.Context())
		w := &eventRecorder{httptest.NewRecorder(), cancel}
		h.ServeHTTP(w, r.WithContext(ctx))
		cancel()
		raw := w.Body.String()
		if w.Code != 200 || w.Header().Get("Content-Type") != "text/event-stream" ||
			!strings.HasPrefix(raw, "id: 3\nevent: job.succeeded\ndata: ") || !strings.Contains(raw, "alice-last") ||
			strings.Count(raw, "\nid: ") != 0 || strings.Contains(raw, "bob-private") {
			t.Fatalf("stream from %+v = %d %q", tc, w.Code, raw)
		}
	}
}

func TestPlatformStreamLiveTail(t *testing.T) {
	db := phase4Store(t)
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	identity := func(name string) string {
		t.Helper()
		user, err := db.UpsertIdentity(ctx, api.UserInfo{Issuer: "issuer", Subject: name, Username: name}, true, false, nil)
		if err != nil {
			t.Fatal(err)
		}
		return user.ID
	}
	alice, bob := identity("alice"), identity("bob")
	record := func(tenant, name string) error {
		return db.RecordEvent(ctx, tenant, name, api.PlatformEvent{
			Kind: "job.succeeded", ResourceName: name, Severity: "info",
		})
	}
	for _, item := range []struct{ tenant, name string }{{alice, "history"}, {bob, "other-tenant"}} {
		if err := record(item.tenant, item.name); err != nil {
			t.Fatal(err)
		}
	}
	token, err := db.NewSession(ctx, alice, nil, time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	h := New(&config.Config{}, nil, nil, nil, nil, nil, Options{Store: db})
	request := func(ctx context.Context) *http.Request {
		r := httptest.NewRequestWithContext(ctx, "GET", "/api/v1/events/stream?tail=1", nil)
		r.AddCookie(&http.Cookie{Name: auth.SessionCookie, Value: token})
		return r
	}

	live, stopLive := context.WithCancel(ctx)
	defer stopLive()
	recorder := httptest.NewRecorder()
	var firstFrame string
	var recordErr error
	flushed := 0
	w := &eventRecorder{recorder, func() {
		flushed++
		if flushed == 1 {
			firstFrame = recorder.Body.String()
			recordErr = record(alice, "arrived-during-startup")
			return
		}
		stopLive()
	}}
	h.ServeHTTP(w, request(live))
	if recordErr != nil {
		t.Fatal(recordErr)
	}
	if got := recorder.Body.String(); recorder.Code != http.StatusOK || firstFrame != "id: 1\n\n" ||
		!strings.Contains(got, "id: 3\nevent: job.succeeded\ndata: ") || !strings.Contains(got, "arrived-during-startup") ||
		strings.Contains(got, "history") || strings.Contains(got, "other-tenant") || ctx.Err() != nil {
		t.Fatalf("live-tail initial frame %q, full stream %d %q", firstFrame, recorder.Code, got)
	}

	// A connection lost after receiving only the checkpoint resumes from it.
	resume, stopResume := context.WithCancel(ctx)
	defer stopResume()
	r := request(resume)
	r.Header.Set("Last-Event-ID", "1")
	resumed := &eventRecorder{httptest.NewRecorder(), stopResume}
	h.ServeHTTP(resumed, r)
	if got := resumed.Body.String(); resumed.Code != http.StatusOK || !strings.HasPrefix(got, "id: 3\nevent: job.succeeded\ndata: ") ||
		!strings.Contains(got, "arrived-during-startup") || strings.Contains(got, "history") {
		t.Fatalf("resumed stream %d %q", resumed.Code, got)
	}
}

type eventRecorder struct {
	*httptest.ResponseRecorder
	cancel context.CancelFunc
}

func TestTenantPatchRevokesSessions(t *testing.T) {
	db := phase4Store(t)
	ctx := t.Context()
	u, err := db.UpsertIdentity(ctx, api.UserInfo{Issuer: "issuer", Subject: "alice", Username: "alice"}, true, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	role, status := "admin", "suspended"
	for _, patch := range []api.TenantPatch{{Role: &role}, {Status: &status}} {
		token, err := db.NewSession(ctx, u.ID, nil, time.Now().Add(time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Patch(ctx, u.ID, patch, "admin"); err != nil {
			t.Fatal(err)
		}
		if _, _, err := db.Session(ctx, token); err == nil {
			t.Fatal("session survived tenant change")
		}
	}
}

func TestPlatformStreamStopsOnRevocation(t *testing.T) {
	db := phase4Store(t)
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	u, err := db.UpsertIdentity(ctx, api.UserInfo{Issuer: "issuer", Subject: "alice", Username: "alice"}, true, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	token, err := db.NewSession(ctx, u.ID, nil, time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	h := New(&config.Config{}, nil, nil, nil, nil, nil, Options{Store: db})
	r := httptest.NewRequestWithContext(ctx, "GET", "/api/v1/events/stream?tail=1", nil)
	r.AddCookie(&http.Cookie{Name: auth.SessionCookie, Value: token})
	flushed, done := make(chan struct{}), make(chan struct{})
	w := &eventRecorder{httptest.NewRecorder(), sync.OnceFunc(func() { close(flushed) })}
	go func() {
		defer close(done)
		h.ServeHTTP(w, r)
	}()
	defer func() { cancel(); <-done }()
	select {
	case <-flushed:
	case <-done:
		t.Fatalf("stream ended before flush: %d", w.Code)
	case <-ctx.Done():
		t.Fatal("stream did not flush")
	}
	if err := db.RevokeSession(ctx, token); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
		if ctx.Err() != nil {
			t.Fatal("stream only stopped after cancellation")
		}
	case <-ctx.Done():
		t.Fatal("revoked stream stayed open")
	}
}

func (w *eventRecorder) Flush() {
	w.ResponseRecorder.Flush()
	w.cancel()
}
