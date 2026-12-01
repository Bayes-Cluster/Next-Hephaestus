package client

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
)

func TestOpenTerminalReturnsStopReason(t *testing.T) {
	for _, tc := range []struct {
		status int
		code   string
	}{{409, "DEV_POD_STOPPED"}, {402, "BILLING_HOLD"}} {
		t.Run(tc.code, func(t *testing.T) {
			h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, `{"error":{"code":"`+tc.code+`","message":"DevPod unavailable"}}`)
			}))
			defer h.Close()
			client, err := NewClient(h.URL, nil)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			_, err = client.OpenTerminal(ctx, "studio")
			var detail api.Error
			if !errors.As(err, &detail) || detail.Code != tc.code {
				t.Fatalf("terminal returned %v, want %s", err, tc.code)
			}
		})
	}
}

func TestGitContext(t *testing.T) {
	dir := MakeTestRepo(t)
	for _, dirty := range []bool{false, true} {
		g, err := GitContext(context.Background(), dir, dirty)
		if err != nil || g.RepoURL != "https://github.com/example/project.git" || len(g.CommitSHA) != 40 {
			t.Fatalf("Git context = %+v, %v", g, err)
		}
		if dirty && !strings.Contains(g.Patch, "-old\n+new") || !dirty && g.Patch != "" {
			t.Fatalf("patch = %q", g.Patch)
		}
	}
}

func TestGitCredentialSubmissionRequiresHTTPS(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("credential-bearing submission reached HTTP server at %s", r.URL.Path)
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer server.Close()
	client, err := NewClient(server.URL, func(context.Context) (string, string, error) {
		return "bearer-fixture", "login-token-fixture", nil
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.WithValue(t.Context(), gitCredentialKey{}, gitCredential{username: "cnb", secret: "repository-fixture"})
	if _, err := client.Submit(ctx, api.SubmitJobRequest{}); err == nil || !strings.Contains(err.Error(), "HTTPS") {
		t.Errorf("Job submission returned %v, want an HTTPS requirement", err)
	}
	if _, err := client.SubmitWorkflow(t.Context(), api.SubmitWorkflowRequest{}); err == nil || !strings.Contains(err.Error(), "HTTPS") {
		t.Errorf("Workflow submission returned %v, want an HTTPS requirement", err)
	}
}
