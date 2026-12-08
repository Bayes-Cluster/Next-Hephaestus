package client_test

import (
	"context"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/client"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/mcp/stdio"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestHTTPAndMCPTools(t *testing.T) {
	dir := client.MakeTestRepo(t)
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
		case "GET /api/v1/data":
			if r.URL.Query().Get("recursive") != "true" {
				t.Error("missing recursive listing flag")
			}
			io.WriteString(w, `{"object_count":1}`)
		case "POST /api/v1/devpods/dev/sync":
			w.WriteHeader(http.StatusNoContent)
		case "GET /api/v1/quota":
			io.WriteString(w, `{"local_queue":{"name":"default"}}`)
		case "GET /api/v1/flavors", "GET /api/v1/datasets":
			io.WriteString(w, "[]")
		case "GET /api/v1/images":
			io.WriteString(w, `[{"name":"ubuntu-dev","image":"ubuntu:24.04","description":"General-purpose development"}]`)
		case "GET /api/v1/jobs":
			if r.URL.Query().Get("status") != "queued" {
				t.Error("missing job filters")
			}
			if r.URL.Query().Get("limit") != "2" {
				t.Error("missing limit")
			}
			if r.URL.Query().Get("history") != "true" {
				t.Error("missing history")
			}
			io.WriteString(w, `[{"name":"demo","pods":[]}]`)
		case "POST /api/v1/jobs":
			if r.Header.Get("X-Heph-Git-Username") != "cnb" || r.Header.Get("X-Heph-Git-Token") != "fixture-secret" {
				t.Error("Job submission omitted local helper credential")
			}
			body, _ := io.ReadAll(r.Body)
			if strings.Contains(string(body), `"group-flavor"`) && !strings.Contains(string(body), `"group":"lab"`) {
				t.Error("Job submission omitted the group")
			}
			if !strings.Contains(string(body), `"repo_url":"https://github.com/example/project.git"`) {
				t.Error("missing Git context")
			}
			if !strings.Contains(string(body), `"group-flavor"`) && !strings.Contains(string(body), `"replicas":2`) {
				t.Error("missing replica count")
			}
			w.WriteHeader(201)
			io.WriteString(w, `{"name":"demo","pods":[]}`)
		case "GET /api/v1/jobs/demo":
			io.WriteString(w, `{"name":"demo","pods":[]}`)
		case "GET /api/v1/jobs/demo/logs":
			if r.URL.Query().Get("uid") != "old-demo" {
				t.Error("missing expected log UID")
			}
			if r.URL.Query().Get("tail_lines") != "8" {
				t.Error("missing tail")
			}
			io.WriteString(w, "training")
		case "DELETE /api/v1/jobs/demo":
			if r.URL.Query().Get("uid") != "old-demo" {
				t.Error("missing expected deletion UID")
			}
			w.WriteHeader(204)
		case "POST /api/v1/devpods", "GET /api/v1/devpods/dev":
			io.WriteString(w, `{"name":"dev","ports":[]}`)
		case "GET /api/v1/devpods":
			io.WriteString(w, `[{"name":"dev","ports":[]}]`)
		case "GET /api/v1/devpods/dev/logs":
			if r.URL.Query().Get("tail_lines") != "7" {
				t.Errorf("unexpected DevPod log query: %s", r.URL.RawQuery)
			}
			io.WriteString(w, "startup output\n")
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
			io.WriteString(w, `{"name":"pipe","nodes":[]}`)
		case "GET /api/v1/workflows/pipe":
			io.WriteString(w, `{"name":"pipe","nodes":[]}`)
		case "GET /api/v1/workflows/pipe/wait":
			if r.URL.Query().Get("uid") != "old-pipe" {
				t.Errorf("workflow wait query %s, want the supplied uid", r.URL.RawQuery)
			}
			io.WriteString(w, `{"name":"pipe","uid":"old-pipe","status":"Succeeded","nodes":[]}`)
		case "GET /api/v1/workflows":
			io.WriteString(w, `[{"name":"pipe","nodes":[]}]`)
		case "GET /api/v1/workflows/pipe/logs":
			if r.URL.Query().Get("node") != "train" || r.URL.Query().Get("tail_lines") != "7" {
				t.Error("missing workflow log options")
			}
			io.WriteString(w, "node-output")
		case "GET /api/v1/usage":
			io.WriteString(w, `{"namespace":"u-alice","active_devpods":1,"isolation_profiles":[]}`)
		case "GET /api/v1/volumes":
			io.WriteString(w, `[{"name":"cache","mounted_by":[]}]`)
		case "POST /api/v1/volumes", "PATCH /api/v1/volumes/cache":
			io.WriteString(w, `{"name":"cache","size":"2Gi","mounted_by":[]}`)
		case "DELETE /api/v1/volumes/cache":
			w.WriteHeader(http.StatusNoContent)
		case "GET /api/v1/billing/summary":
			io.WriteString(w, `{"mode":"showback","currency":"USD","balance_micros":50,"breakdown":[]}`)
		case "GET /api/v1/groups":
			io.WriteString(w, `[{"id":"lab","display_name":"Lab","role":"member","default":true}]`)
		case "PUT /api/v1/groups/lab/default":
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(404)
			io.WriteString(w, `{"error":{"code":"NOT_FOUND","message":"missing job"}}`)
		}
	}))
	defer httpServer.Close()
	c, err := client.NewClient(httpServer.URL, func(context.Context) (string, string, error) { return "token", "", nil })
	if err != nil {
		t.Fatal(err)
	}
	client.SetTestTransport(c, httpServer.Client().Transport)
	ctx := context.Background()
	if _, err := c.GetJob(ctx, "missing"); err == nil || !strings.Contains(err.Error(), "NOT_FOUND") {
		t.Fatalf("error = %v", err)
	}
	st, ct := sdk.NewInMemoryTransports()
	session, err := stdio.NewServer(c).Connect(ctx, st, nil)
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
		{"list_data", "object_count", map[string]any{"recursive": true}},
		{"sync_devpod", "synced", map[string]any{"name": "dev", "local_dir": dir}},
		{"create_volume", "cache", map[string]any{"name": "cache", "size": "2Gi"}},
		{"resize_volume", "2Gi", map[string]any{"name": "cache", "size": "2Gi"}},
		{"delete_volume", "deleted", map[string]any{"name": "cache"}},
		{"get_quota", "default", nil}, {"list_flavors", `{"items":[]}`, nil}, {"list_datasets", `{"items":[]}`, nil},
		{"list_images", `"name":"ubuntu-dev"`, nil},
		{"submit_job", "demo", map[string]any{"working_dir": dir, "use_local_git_credential": true, "flavor": "cpu-small", "image": "python", "replicas": 2, "command": []string{"python", "train.py"}}},
		{"submit_job", "demo", map[string]any{"working_dir": dir, "use_local_git_credential": true, "flavor": "group-flavor", "image": "python", "group": "lab", "command": []string{"true"}}},
		{"list_jobs", "demo", map[string]any{"limit": 2, "status": "queued", "history": true}},
		{"get_job", "demo", map[string]any{"name": "demo"}},
		{"get_job_logs", "training", map[string]any{"name": "demo", "tail_lines": 8, "uid": "old-demo"}},
		{"cancel_job", "demo", map[string]any{"name": "demo", "uid": "old-demo"}},
		{"create_devpod", "dev", map[string]any{"name": "dev", "flavor": "cpu-small", "image": "pytorch-cpu"}},
		{"list_devpods", "dev", nil},
		{"get_devpod", "dev", map[string]any{"name": "dev"}},
		{"get_devpod_logs", "startup output", map[string]any{"name": "dev", "tail_lines": 7}},
		{"delete_devpod", "dev", map[string]any{"name": "dev"}},
		{"submit_workflow", "pipe", map[string]any{"working_dir": dir, "use_local_git_credential": true, "dag": []map[string]any{{"name": "train", "command": []string{"true"}}}}},
		{"list_workflows", "pipe", nil},
		{"get_workflow", "pipe", map[string]any{"name": "pipe"}},
		{"wait_for_workflow", "pipe", map[string]any{"name": "pipe", "uid": "old-pipe", "timeout_seconds": 1}},
		{"get_workflow_logs", "node-output", map[string]any{"name": "pipe", "node": "train", "tail_lines": 7}},
		{"cancel_workflow", `"status":"termination_requested"`, map[string]any{"name": "pipe"}},
		{"delete_workflow", "pipe", map[string]any{"name": "pipe"}},
		{"get_usage", "u-alice", nil},
		{"get_billing_summary", `"balance_micros":50`, nil},
		{"list_groups", `"id":"lab"`, nil},
		{"set_default_group", `"group":"lab","status":"default"`, map[string]any{"group": "lab"}},
	} {
		result, err := cs.CallTool(ctx, &sdk.CallToolParams{Name: tc.name, Arguments: tc.args})
		if err != nil || result.IsError || len(result.Content) == 0 || !strings.Contains(result.Content[0].(*sdk.TextContent).Text, tc.want) {
			t.Errorf("%s = %+v, %v", tc.name, result, err)
		}
	}
}
