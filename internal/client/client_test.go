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

func TestJobWaitPinsUID(t *testing.T) {
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		if requests == 1 {
			io.WriteString(w, `{"name":"train","uid":"old","status":"Running"}`)
			return
		}
		if r.URL.Query().Get("uid") != "old" {
			t.Error("wait lost the first observed UID")
		}
		w.WriteHeader(http.StatusConflict)
		io.WriteString(w, `{"error":{"code":"CONFLICT","message":"Job instance changed"}}`)
	}))
	defer server.Close()
	client, err := NewClient(server.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = client.WaitJob(t.Context(), "train", 5)
	if err == nil || !strings.Contains(err.Error(), "Job instance changed") || requests != 2 {
		t.Fatalf("wait returned %v after %d requests", err, requests)
	}
}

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
			err = client.JobLogRecords(t.Context(), "example", api.PodStatusInfo{Name: "worker"}, "", true, func(event api.LogEvent) error {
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
	if _, err := client.CreateDevPod(ctx, api.CreateDevPodRequest{}); err == nil || !strings.Contains(err.Error(), "HTTPS") {
		t.Errorf("DevPod creation returned %v, want an HTTPS requirement", err)
	}
}

func TestGroupScopedReadsSelectTheGroup(t *testing.T) {
	var requested []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requested = append(requested, r.URL.RequestURI())
		w.Header().Set("Content-Type", "application/json")
		if strings.HasPrefix(r.URL.Path, "/api/v1/datasets") {
			_, _ = io.WriteString(w, `[]`)
			return
		}
		_, _ = io.WriteString(w, `{}`)
	}))
	defer server.Close()
	client, err := NewClient(server.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	// An empty group leaves the choice to the server, which reads the caller's default group.
	for _, read := range []func(string) error{
		func(group string) error { _, err := client.Quota(ctx, group); return err },
		func(group string) error { _, err := client.Datasets(ctx, group); return err },
		func(group string) error { _, err := client.BillingSummary(ctx, group); return err },
		func(group string) error { _, err := client.Usage(ctx, group); return err },
		func(group string) error {
			_, err := client.ListArtifacts(ctx, api.ArtifactListOptions{Type: "model"}, group)
			return err
		},
		func(group string) error { _, err := client.BillingLedger(ctx, group, 10, 0); return err },
		func(group string) error { _, err := client.BillingUsage(ctx, group, "", ""); return err },
	} {
		for _, group := range []string{"", "research"} {
			if err := read(group); err != nil {
				t.Fatal(err)
			}
		}
	}
	want := []string{
		"/api/v1/quota", "/api/v1/quota?group=research",
		"/api/v1/datasets", "/api/v1/datasets?group=research",
		"/api/v1/billing/summary", "/api/v1/billing/summary?group=research",
		"/api/v1/usage", "/api/v1/usage?group=research",
		"/api/v1/artifacts?type=model", "/api/v1/artifacts?group=research&type=model",
		"/api/v1/billing/ledger?limit=10", "/api/v1/billing/ledger?group=research&limit=10",
		"/api/v1/billing/usage?from=&to=", "/api/v1/billing/usage?from=&group=research&to=",
	}
	if !slices.Equal(requested, want) {
		t.Fatalf("requested %q, want %q", requested, want)
	}
}

func TestJobHistoryMetricsRequest(t *testing.T) {
	var requestURI string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestURI = r.URL.RequestURI()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"points":[{"tag":"loss","step":7,"wall_time":1,"value":0.31}],"next":"aGk","collection":"complete"}`)
	}))
	defer server.Close()
	client, err := NewClient(server.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	// The empty group is left to the server, which reads the caller's default group.
	page, err := client.JobHistoryMetrics(ctx, "train-1", "", 0, "")
	if err != nil || requestURI != "/api/v1/job-history/train-1/metrics" {
		t.Fatalf("metrics request = %q, %v", requestURI, err)
	}
	if len(page.Points) != 1 || page.Points[0].Tag != "loss" || page.Points[0].Step != 7 || page.Next != "aGk" || page.Collection != "complete" {
		t.Fatalf("metrics page = %+v", page)
	}
	page, err = client.JobHistoryMetrics(ctx, "train-1", "research", 50, "aGk")
	if err != nil || requestURI != "/api/v1/job-history/train-1/metrics?after=aGk&group=research&limit=50" {
		t.Fatalf("paged metrics request = %q, %v", requestURI, err)
	}
	if _, err := client.JobHistoryMetrics(ctx, "../etc", "", 0, ""); err == nil || !strings.Contains(err.Error(), "invalid resource name") {
		t.Fatalf("path uid = %v, want the coded refusal", err)
	}
}

func TestGroupSelection(t *testing.T) {
	var requests []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests = append(requests, r.Method+" "+r.URL.RequestURI())
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet {
			_, _ = io.WriteString(w, `[{"id":"lab","role":"member","default":true}]`)
		}
	}))
	defer server.Close()
	client, err := NewClient(server.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	groups, err := client.Groups(t.Context())
	if err != nil || !slices.Equal(groups, []api.GroupMembership{{ID: "lab", Role: "member", Default: true}}) {
		t.Fatalf("groups = %+v, %v", groups, err)
	}
	if err := client.SetDefaultGroup(t.Context(), "lab"); err != nil {
		t.Fatal(err)
	}
	if err := client.SetDefaultGroup(t.Context(), "../lab"); err == nil {
		t.Fatal("setting a group that is not a resource name succeeded")
	}
	if want := []string{"GET /api/v1/groups", "PUT /api/v1/groups/lab/default"}; !slices.Equal(requests, want) {
		t.Fatalf("requested %q, want %q", requests, want)
	}
}

func TestSubmitInputCarriesTheGroup(t *testing.T) {
	req, err := (SubmitInput{WorkingDir: MakeTestRepo(t), Command: []string{"true"}, Group: "lab"}).Request(t.Context())
	if err != nil || req.Group != "lab" {
		t.Fatalf("submission group = %q, %v, want lab", req.Group, err)
	}
}
