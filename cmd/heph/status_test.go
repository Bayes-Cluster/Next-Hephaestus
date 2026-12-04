package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestStatus(t *testing.T) {
	for _, mode := range []string{"server default", "local default", "explicit", "empty", "billing failure", "usage failure", "text"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("XDG_CONFIG_HOME", t.TempDir())
			group, billingQuery, balance := "alpha", "", 12000000
			args := []string{"status"}
			if mode != "text" {
				args = append(args, "--json")
			}
			if mode == "local default" || mode == "explicit" {
				setLocalDefaults(t, "default_group: beta\n")
				group, billingQuery, balance = "beta", "beta", 24000000
			}
			if mode == "explicit" {
				args = append(args, "--group", "alpha")
				group, billingQuery, balance = "alpha", "alpha", 12000000
			}
			jobs, devpods, workflows := 1, 2, 3
			if mode == "empty" {
				jobs, devpods, workflows = 0, 0, 0
			}
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/api/v1/billing/summary":
					if r.URL.Query().Get("group") != billingQuery {
						t.Errorf("billing query = %s, want group %q", r.URL, billingQuery)
					}
					if mode == "billing failure" {
						http.Error(w, "unavailable", http.StatusServiceUnavailable)
						return
					}
					fmt.Fprintf(w, `{"group_id":%q,"balance_micros":%d,"currency":"USD"}`, group, balance)
				case "/api/v1/usage":
					if r.URL.Query().Get("group") != group {
						t.Errorf("usage query = %s, want group %q", r.URL, group)
					}
					if mode == "usage failure" {
						http.Error(w, "unavailable", http.StatusServiceUnavailable)
						return
					}
					fmt.Fprintf(w, `{"active_jobs":%d,"active_devpods":%d,"active_workflows":%d,"quota":{"cluster_queue":{"name":%q}}}`, jobs, devpods, workflows, group+"-queue")
				default:
					t.Errorf("unexpected request %s", r.URL)
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			transport := http.DefaultTransport
			http.DefaultTransport = server.Client().Transport
			t.Cleanup(func() { http.DefaultTransport = transport })
			t.Setenv("HEPH_SERVER", server.URL)
			t.Setenv("HEPH_TOKEN", "fixture")
			out, err := runCLI(t, args...)
			if strings.HasSuffix(mode, "failure") {
				if err == nil || out != "" {
					t.Fatalf("expected error with empty stdout, got %q, %v", out, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if mode == "text" {
				for _, want := range []string{"alpha", "alpha-queue", "$12.00", "1 jobs, 2 devpods, 3 workflows"} {
					if !strings.Contains(out, want) {
						t.Errorf("missing %q in %q", want, out)
					}
				}
				return
			}
			var got map[string]any
			if err := json.Unmarshal([]byte(out), &got); err != nil {
				t.Fatal(err)
			}
			for key, want := range map[string]any{
				"group_id": group, "balance_micros": float64(balance), "currency": "USD",
				"active_jobs": float64(jobs), "active_devpods": float64(devpods), "active_workflows": float64(workflows),
			} {
				if got[key] != want {
					t.Errorf("%s = %v, want %v", key, got[key], want)
				}
			}
			quota, _ := got["quota"].(map[string]any)
			queue, _ := quota["cluster_queue"].(map[string]any)
			if queue["name"] != group+"-queue" {
				t.Errorf("quota = %v", quota)
			}
		})
	}
}
