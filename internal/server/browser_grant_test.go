package server

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/auth"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/k8s"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	apps "k8s.io/api/apps/v1"
	core "k8s.io/api/core/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

// An app-login grant redeems once, dies with the browser session that minted it, and a proxy
// cookie sealed before this deploy carries no session and fails closed.
func TestAppLoginGrantAndSessionBinding(t *testing.T) {
	db := phase4Store(t)
	identity, err := db.UpsertIdentity(t.Context(), api.UserInfo{Issuer: "issuer", Subject: "user", Username: "alice"}, true, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	session, err := db.NewSession(t.Context(), identity.ID, nil, time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{Web: config.Web{PublicURL: "http://console.example.com", ProxyWildcardDomain: "*.apps.example.com"}}
	d := &apps.Deployment{ObjectMeta: meta.ObjectMeta{Name: "studio", Namespace: identity.Namespace, Labels: map[string]string{
		"next-hephaestus.io/managed-by": "next-hephaestus", "next-hephaestus.io/kind": "devpod", "next-hephaestus.io/devpod": "studio",
	}}}
	d.Spec.Template.Spec.Containers = []core.Container{{Ports: []core.ContainerPort{{ContainerPort: 8888}}}}
	h := New(cfg, nil, nil, k8s.New(fake.NewSimpleClientset(d), nil, cfg), nil, nil, Options{Store: db})
	appOrigin := "http://8888--studio--alice.apps.example.com"

	redirect := func() *url.URL {
		t.Helper()
		open := httptest.NewRequest("GET", "http://console.example.com/auth/app-redirect?devpod=studio&port=8888", nil)
		open.AddCookie(&http.Cookie{Name: auth.SessionCookie, Value: session})
		w := checkRequest(t, h, open, 302, "")
		target, err := url.Parse(w.Header().Get("Location"))
		if err != nil {
			t.Fatal(err)
		}
		return target
	}

	target := redirect()
	cookies := checkRequest(t, h, httptest.NewRequest("GET", target.String(), nil), 302, "").Result().Cookies()
	if len(cookies) != 1 || cookies[0].Name != auth.AppCookie {
		t.Fatalf("no app cookie: %v", cookies)
	}

	// The same URL is the same grant: the replay is refused, not a second login.
	replay := checkRequest(t, h, httptest.NewRequest("GET", target.String(), nil), 409, "already used")
	if len(replay.Result().Cookies()) != 0 {
		t.Fatalf("replay minted a cookie: %v", replay.Result().Cookies())
	}

	// A fresh grant redeems, so the flow is not broken for everyone.
	cookies = checkRequest(t, h, httptest.NewRequest("GET", redirect().String(), nil), 302, "").Result().Cookies()
	if len(cookies) != 1 || cookies[0].Name != auth.AppCookie {
		t.Fatalf("second grant minted no cookie: %v", cookies)
	}

	// The app session lives only while the browser session does; logout deletes the row.
	proxied := httptest.NewRequest("GET", appOrigin+"/", nil)
	proxied.AddCookie(cookies[0])
	checkRequest(t, h, proxied, 409, "NOT_READY")
	if err := db.RevokeSession(t.Context(), session); err != nil {
		t.Fatal(err)
	}
	checkRequest(t, h, proxied, 401, "the browser session that started this app is gone")

	// A cookie sealed before this deploy carries no session and fails closed.
	signer := auth.NewSigner(cfg.Web.SigningKey)
	legacy := appGrant{TenantID: identity.ID, Host: "8888--studio--alice.apps.example.com", Name: "studio", Port: "8888",
		Expires: time.Now().Add(time.Hour).Unix()}
	legacyRequest := httptest.NewRequest("GET", appOrigin+"/", nil)
	legacyRequest.AddCookie(&http.Cookie{Name: auth.AppCookie, Value: signer.Seal("app-session", legacy)})
	checkRequest(t, h, legacyRequest, 401, "valid app session required")
}
