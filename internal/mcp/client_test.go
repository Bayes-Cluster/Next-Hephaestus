package mcp

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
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

func makeRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	git := func(args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %s (%v)", args, output, err)
		}
	}
	git("init", "-q")
	git("remote", "add", "origin", "https://github.com/example/project.git")
	file := filepath.Join(dir, "train.py")
	if err := os.WriteFile(file, []byte("old\n"), 0600); err != nil {
		t.Fatal(err)
	}
	git("add", "train.py")
	git("-c", "user.name=Test", "-c", "user.email=test@example.com", "-c", "commit.gpgsign=false", "commit", "-qm", "initial")
	if err := os.WriteFile(file, []byte("new\n"), 0600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestGitContext(t *testing.T) {
	dir := makeRepo(t)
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

func TestHTTPAndMCPTools(t *testing.T) {
	dir := makeRepo(t)
	t.Setenv("GIT_CONFIG_COUNT", "3")
	t.Setenv("GIT_CONFIG_KEY_0", "credential.helper")
	t.Setenv("GIT_CONFIG_VALUE_0", "")
	t.Setenv("GIT_CONFIG_KEY_1", "credential.useHttpPath")
	t.Setenv("GIT_CONFIG_VALUE_1", "true")
	t.Setenv("GIT_CONFIG_KEY_2", "credential.helper")
	t.Setenv("GIT_CONFIG_VALUE_2", `!f() { input=$(cat); case "$input" in *path=example/project.git*) printf 'username=cnb\npassword=fixture-secret\n';; esac; }; f`)
	httpServer := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer token" {
			t.Error("missing bearer token")
			w.WriteHeader(401)
			return
		}
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v1/quota":
			io.WriteString(w, `{"local_queue":{"name":"default"}}`)
		case "GET /api/v1/flavors", "GET /api/v1/datasets":
			io.WriteString(w, "[]")
		case "GET /api/v1/images":
			io.WriteString(w, `[{"name":"ubuntu-dev","image":"ubuntu:24.04","description":"General-purpose development"}]`)
		case "GET /api/v1/jobs":
			if r.URL.Query().Get("limit") != "2" {
				t.Error("missing limit")
			}
			io.WriteString(w, `[{"name":"demo"}]`)
		case "POST /api/v1/jobs":
			if r.Header.Get("X-Heph-Git-Username") != "cnb" || r.Header.Get("X-Heph-Git-Token") != "fixture-secret" {
				t.Error("Job submission omitted local helper credential")
			}
			body, _ := io.ReadAll(r.Body)
			if !strings.Contains(string(body), `"repo_url":"https://github.com/example/project.git"`) {
				t.Error("missing Git context")
			}
			if !strings.Contains(string(body), `"kind":"jobset"`) || !strings.Contains(string(body), `"replicas":2`) {
				t.Error("missing JobSet kind or replica count")
			}
			w.WriteHeader(201)
			io.WriteString(w, `{"name":"demo"}`)
		case "GET /api/v1/jobs/demo":
			io.WriteString(w, `{"name":"demo"}`)
		case "GET /api/v1/jobs/demo/logs":
			if r.URL.Query().Get("tail_lines") != "8" {
				t.Error("missing tail")
			}
			io.WriteString(w, "training")
		case "DELETE /api/v1/jobs/demo":
			w.WriteHeader(204)
		case "POST /api/v1/devpods", "GET /api/v1/devpods/dev":
			io.WriteString(w, `{"name":"dev"}`)
		case "GET /api/v1/devpods":
			io.WriteString(w, `[{"name":"dev"}]`)
		case "DELETE /api/v1/devpods/dev", "DELETE /api/v1/workflows/pipe":
			w.WriteHeader(204)
		case "POST /api/v1/workflows/pipe/terminate":
			w.WriteHeader(204)
		case "POST /api/v1/workflows":
			if r.Header.Get("X-Heph-Git-Username") != "cnb" || r.Header.Get("X-Heph-Git-Token") != "fixture-secret" {
				t.Error("Workflow submission omitted local helper credential")
			}
			body, _ := io.ReadAll(r.Body)
			if !strings.Contains(string(body), `"dag":[{"name":"train","command":["true"]}]`) {
				t.Error("missing workflow DAG")
			}
			io.WriteString(w, `{"name":"pipe"}`)
		case "GET /api/v1/workflows/pipe":
			io.WriteString(w, `{"name":"pipe"}`)
		case "GET /api/v1/workflows":
			io.WriteString(w, `[{"name":"pipe"}]`)
		case "GET /api/v1/workflows/pipe/logs":
			if r.URL.Query().Get("node") != "train" || r.URL.Query().Get("tail_lines") != "7" {
				t.Error("missing workflow log options")
			}
			io.WriteString(w, "node-output")
		case "GET /api/v1/usage":
			io.WriteString(w, `{"namespace":"u-alice","active_devpods":1}`)
		case "GET /api/v1/volumes":
			io.WriteString(w, `[{"name":"cache"}]`)
		case "POST /api/v1/volumes", "PATCH /api/v1/volumes/cache":
			io.WriteString(w, `{"name":"cache","size":"2Gi"}`)
		case "DELETE /api/v1/volumes/cache":
			w.WriteHeader(http.StatusNoContent)
		case "GET /api/v1/billing/summary":
			io.WriteString(w, `{"mode":"showback","currency":"USD","balance_micros":50,"breakdown":[]}`)
		default:
			w.WriteHeader(404)
			io.WriteString(w, `{"error":{"code":"NOT_FOUND","message":"missing job"}}`)
		}
	}))
	defer httpServer.Close()
	client, err := NewClient(httpServer.URL, func(context.Context) (string, string, error) { return "token", "", nil })
	if err != nil {
		t.Fatal(err)
	}
	client.http.Transport = httpServer.Client().Transport
	ctx := context.Background()
	if _, err := client.GetJob(ctx, "missing"); err == nil || !strings.Contains(err.Error(), "NOT_FOUND") {
		t.Fatalf("error = %v", err)
	}
	st, ct := sdk.NewInMemoryTransports()
	session, err := NewServer(client).Connect(ctx, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	cs, err := sdk.NewClient(&sdk.Implementation{Name: "test", Version: "1"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	list, err := cs.ListTools(ctx, nil)
	if err != nil || len(list.Tools) == 0 {
		t.Fatalf("tools = %v, %v", list, err)
	}
	tools := make(map[string]bool)
	for _, tool := range list.Tools {
		tools[tool.Name] = true
	}
	for _, name := range []string{"whoami", "new_artifact_version", "import_artifact", "list_storage_sources", "retry_export", "get_devpod_metrics", "get_job_metrics", "update_devpod"} {
		if !tools[name] {
			t.Errorf("missing tool %s", name)
		}
	}
	if tools["resize_devpod"] {
		t.Error("redundant resize_devpod tool is still registered")
	}
	for _, tc := range []struct {
		name, want string
		args       map[string]any
	}{
		{"list_volumes", "cache", nil},
		{"create_volume", "cache", map[string]any{"name": "cache", "size": "2Gi"}},
		{"resize_volume", "2Gi", map[string]any{"name": "cache", "size": "2Gi"}},
		{"delete_volume", "deleted", map[string]any{"name": "cache"}},
		{"get_quota", "default", nil}, {"list_flavors", "[]", nil}, {"list_datasets", "[]", nil},
		{"list_images", `{"name":"ubuntu-dev","image":"ubuntu:24.04","description":"General-purpose development"}`, nil},
		{"submit_job", "demo", map[string]any{"working_dir": dir, "use_local_git_credential": true, "flavor": "cpu-small", "image": "python", "kind": "jobset", "replicas": 2, "command": []string{"python", "train.py"}}},
		{"list_jobs", "demo", map[string]any{"limit": 2}},
		{"get_job", "demo", map[string]any{"name": "demo"}},
		{"get_job_logs", "training", map[string]any{"name": "demo", "tail_lines": 8}},
		{"cancel_job", "demo", map[string]any{"name": "demo"}},
		{"create_devpod", "dev", map[string]any{"name": "dev", "flavor": "cpu-small", "image": "pytorch-cpu"}},
		{"list_devpods", "dev", nil},
		{"get_devpod", "dev", map[string]any{"name": "dev"}},
		{"delete_devpod", "dev", map[string]any{"name": "dev"}},
		{"submit_workflow", "pipe", map[string]any{"working_dir": dir, "use_local_git_credential": true, "dag": []map[string]any{{"name": "train", "command": []string{"true"}}}}},
		{"list_workflows", "pipe", nil},
		{"get_workflow", "pipe", map[string]any{"name": "pipe"}},
		{"get_workflow_logs", "node-output", map[string]any{"name": "pipe", "node": "train", "tail_lines": 7}},
		{"cancel_workflow", `"status":"termination_requested"`, map[string]any{"name": "pipe"}},
		{"delete_workflow", "pipe", map[string]any{"name": "pipe"}},
		{"get_usage", "u-alice", nil},
		{"get_billing_summary", `"balance_micros":50`, nil},
	} {
		result, err := cs.CallTool(ctx, &sdk.CallToolParams{Name: tc.name, Arguments: tc.args})
		if err != nil || result.IsError || len(result.Content) == 0 || !strings.Contains(result.Content[0].(*sdk.TextContent).Text, tc.want) {
			t.Errorf("%s = %+v, %v", tc.name, result, err)
		}
	}
}
