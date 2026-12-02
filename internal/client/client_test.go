package client

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
)

func TestJobLogRecordsFollowEnd(t *testing.T) {
	const record = "data: {\"pod\":\"worker\",\"line\":\"finished\",\"cursor\":\"2026-12-02T12:00:00Z/1\"}\n\n"
	const complete = "event: complete\ndata: {}\n\n"
	for _, tc := range []struct {
		name      string
		end       string
		truncated bool
		want      error
	}{
		{name: "completed", end: complete},
		{name: "completed before HTTP truncation", end: complete, truncated: true},
		{name: "missing completion", want: io.ErrUnexpectedEOF},
		{name: "incomplete completion", end: "event: complete\ndata: {}\n", want: io.ErrUnexpectedEOF},
		{name: "truncated HTTP response", truncated: true, want: io.ErrUnexpectedEOF},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				if tc.truncated {
					w.Header().Set("Content-Length", "4096")
				}
				_, _ = io.WriteString(w, record+tc.end)
			}))
			defer server.Close()
			client, err := NewClient(server.URL, nil)
			if err != nil {
				t.Fatal(err)
			}
			var lines []string
			err = client.JobLogRecords(t.Context(), "example", "worker", "", true, func(event api.LogEvent) error {
				lines = append(lines, event.Line)
				return nil
			}, func(warning string) { t.Errorf("unexpected warning: %s", warning) })
			if !errors.Is(err, tc.want) || !slices.Equal(lines, []string{"finished"}) {
				t.Fatalf("lines = %q, error = %v, want one line and %v", lines, err, tc.want)
			}
		})
	}
}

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
