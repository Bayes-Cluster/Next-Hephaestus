package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/auth"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
)

func TestRuntimeSettingsAdmin(t *testing.T) {
	db := phase4Store(t)
	cfg, err := config.Load("../../configs/server.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Web.PublicURL = "http://example.com"
	h := New(cfg, nil, nil, nil, nil, nil, Options{Store: db})
	session := func(name string, admin bool) string {
		t.Helper()
		u, err := db.UpsertIdentity(t.Context(), api.UserInfo{Issuer: "issuer", Subject: name, Username: name}, true, admin, nil)
		if err != nil {
			t.Fatal(err)
		}
		token, err := db.NewSession(t.Context(), u.ID, nil, time.Now().Add(time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		return token
	}
	admin, member := session("alice", true), session("bob", false)
	request := func(token, method, path, body string, status int, contains string) {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.AddCookie(&http.Cookie{Name: auth.SessionCookie, Value: token})
		r.Header.Set("Origin", cfg.Web.PublicURL)
		checkRequest(t, h, r, status, contains)
	}
	const base = "/api/v1/admin/settings"
	const ttl = base + "/workload.finished_ttl_seconds"
	request(member, "GET", base, "", 403, "administrator role required")
	request(member, "PATCH", ttl, `{"value":123}`, 403, "administrator role required")
	request(member, "DELETE", ttl, "", 403, "administrator role required")
	request(admin, "GET", base, "", 200, `"override":null`)
	request(admin, "PATCH", ttl, `{"value":null}`, 400, "requires a non-null value")
	invalidYAML := *cfg
	invalidYAML.Workload.FinishedTTLSeconds = 0
	request(admin, "PATCH", ttl, `{"value":0}`, 400, invalidYAML.Validate().Error())
	request(admin, "PATCH", ttl, `{"value":123}`, 200, `"override":123`)
	request(admin, "GET", base, "", 200, `"effective":123`)
	request(admin, "DELETE", ttl, "", 200, `"override":null`)
	entries, total, err := db.AuditPage(t.Context(), 10, 0, "")
	if err != nil || total != 2 {
		t.Fatalf("audit entries = %v, total = %d, error = %v", entries, total, err)
	}
	for _, entry := range entries {
		if entry.Actor != "alice" || entry.Target != "workload.finished_ttl_seconds" {
			t.Fatalf("unexpected audit entry: %+v", entry)
		}
		if entry.Action == "runtime_setting.update" && entry.Detail != `{"effective":123}` {
			t.Fatalf("unexpected audit detail: %s", entry.Detail)
		}
	}
}
