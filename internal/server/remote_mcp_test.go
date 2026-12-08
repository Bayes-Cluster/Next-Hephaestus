package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/auth"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/k8s"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/tenant"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/utils/ptr"
)

func TestRemoteMCP(t *testing.T) {
	cfg, err := config.Load("../../configs/server.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Web.PublicURL = "https://heph.example.com"
	cfg.Auth.IssuerURL = "https://identity.example.com"
	cfg.Tenant.AutoApprove = true
	cfg.Git.AllowedHosts = []string{"private.example.com", "public.example.com"}
	cfg.Git.CredentialHosts = []string{"private.example.com"}
	cfg.Auth.DevStaticTokens = map[string]string{"alice-token": "alice", "bob-token": "bob"}
	verifier, err := auth.NewStaticVerifier(cfg.Auth)
	if err != nil {
		t.Fatal(err)
	}
	db := phase4Store(t)
	alice, err := db.UpsertIdentity(t.Context(), api.UserInfo{Issuer: "heph:dev-static", Subject: "alice", Username: "alice"}, true, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	// Tools act under the caller's default group unless the tool names another one.
	if _, err := db.CreateGroup(t.Context(), api.CreateGroupRequest{DisplayName: "lab"}, "admin"); err != nil {
		t.Fatal(err)
	}
	if err := db.SetGroupMember(t.Context(), api.UserInfo{Role: "admin"}, "lab", alice.ID, "member"); err != nil {
		t.Fatal(err)
	}
	if err := db.SetDefaultGroup(t.Context(), alice.ID, "lab"); err != nil {
		t.Fatal(err)
	}
	cookie, err := db.NewSession(t.Context(), alice.ID, nil, time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}

	client := fake.NewSimpleClientset()
	dyn := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme())
	handler := New(cfg, verifier, tenant.New(client, dyn, cfg), k8s.New(client, dyn, cfg), nil, nil, Options{Store: db})
	for _, path := range []string{"/.well-known/oauth-protected-resource", "/.well-known/oauth-protected-resource/mcp"} {
		res := checkRequest(t, handler, httptest.NewRequest(http.MethodGet, "http://internal.example.com"+path, nil), http.StatusOK, "")
		var got struct {
			Resource string   `json:"resource"`
			Issuers  []string `json:"authorization_servers"`
			Methods  []string `json:"bearer_methods_supported"`
		}
		if err := json.Unmarshal(res.Body.Bytes(), &got); err != nil || got.Resource != "https://heph.example.com/mcp" ||
			!slices.Equal(got.Issuers, []string{"https://identity.example.com"}) || !slices.Equal(got.Methods, []string{"header"}) {
			t.Fatalf("GET %s: %+v, %v", path, got, err)
		}
	}
	for _, tc := range []struct {
		name, token, cookie string
	}{
		{name: "anonymous"},
		{name: "cookie only", cookie: cookie},
		{name: "invalid bearer", token: "wrong-token", cookie: cookie},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
			req.Header.Set("Accept", "application/json, text/event-stream")
			req.Header.Set("Content-Type", "application/json")
			if tc.token != "" {
				req.Header.Set("Authorization", "Bearer "+tc.token)
			}
			if tc.cookie != "" {
				req.AddCookie(&http.Cookie{Name: auth.SessionCookie, Value: tc.cookie})
			}
			res := checkRequest(t, handler, req, http.StatusUnauthorized, "UNAUTHENTICATED")
			if got := res.Header().Get("WWW-Authenticate"); got != `Bearer realm="next-hephaestus-mcp", resource_metadata="https://heph.example.com/.well-known/oauth-protected-resource/mcp"` {
				t.Fatalf("unexpected Bearer challenge: %q", got)
			}
		})
	}

	// Drive the actual SDK client through the real router without a listening socket.
	var gitToken atomic.Pointer[string]
	session := func(token string) *sdk.ClientSession {
		t.Helper()
		client := sdk.NewClient(&sdk.Implementation{Name: "test"}, nil)
		transport := &sdk.StreamableClientTransport{Endpoint: "http://test/mcp", HTTPClient: &http.Client{
			Transport: remoteFixtureTransport{handler: handler, token: token, gitToken: &gitToken},
		}}
		session, err := client.Connect(t.Context(), transport, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = session.Close() })
		return session
	}
	aliceSession := session("alice-token")
	if got, want := aliceSession.InitializeResult().ServerInfo.Version, "dev"; got != want {
		t.Errorf("MCP server version = %q, want %q", got, want)
	}
	list, err := aliceSession.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"submit_job", "wait_for_job", "create_devpod", "update_devpod", "list_volumes", "list_data", "list_secrets", "get_billing_summary"} {
		if !slices.ContainsFunc(list.Tools, func(tool *sdk.Tool) bool { return tool.Name == name }) {
			t.Errorf("missing remote tool %s", name)
		}
	}
	if slices.ContainsFunc(list.Tools, func(tool *sdk.Tool) bool { return tool.Name == "resize_devpod" }) {
		t.Error("redundant resize_devpod tool is still registered remotely")
	}
	for _, tool := range list.Tools {
		if tool.Name != "create_devpod" && tool.Name != "update_devpod" {
			continue
		}
		raw, _ := json.Marshal(tool.InputSchema)
		if !strings.Contains(string(raw), `"max_runtime_minutes"`) || !strings.Contains(string(raw), "stop, delete, or off") {
			t.Errorf("%s schema does not expose idle deletion and the runtime limit: %s", tool.Name, raw)
		}
	}
	result, err := aliceSession.CallTool(t.Context(), &sdk.CallToolParams{
		Name: "wait_for_job", Arguments: map[string]any{"name": "example", "timeout_seconds": 301},
	})
	if err != nil || !result.IsError || !strings.Contains(result.Content[0].(*sdk.TextContent).Text, "between 1 and 300") {
		t.Fatalf("wait_for_job timeout validation: %+v, %v", result, err)
	}
	if slices.ContainsFunc(list.Tools, func(tool *sdk.Tool) bool { return tool.Name == "sync_devpod" }) {
		t.Error("remote tools include local workspace sync")
	}

	call := func(session *sdk.ClientSession, name string, args map[string]any) string {
		t.Helper()
		result, err := session.CallTool(t.Context(), &sdk.CallToolParams{Name: name, Arguments: args})
		if err != nil || result.IsError || len(result.Content) != 1 {
			t.Fatalf("%s: %+v, %v", name, result, err)
		}
		return result.Content[0].(*sdk.TextContent).Text
	}
	var volume api.VolumeInfo
	if err := json.Unmarshal([]byte(call(aliceSession, "create_volume", map[string]any{"name": "studio", "size": "1Gi"})), &volume); err != nil || volume.Name != "studio" {
		t.Fatalf("create_volume result = %+v, %v", volume, err)
	}
	if volumes := call(session("bob-token"), "list_volumes", nil); volumes != `{"items":[]}` {
		t.Fatalf("Bob's volumes = %q", volumes)
	}
	for _, tool := range []string{"submit_job", "submit_workflow"} {
		t.Run(tool, func(t *testing.T) {
			for _, tc := range []struct {
				name, host, token, group string
				wantSecret, wantError    bool
			}{
				{"private", "private.example.com", "fixture-repository-token", "", true, false},
				{"no-token", "private.example.com", "", "", false, false},
				{"public", "public.example.com", "fixture-repository-token", "lab", false, false},
				{"denied", "unknown.example.com", "fixture-repository-token", "", false, true},
				{"other-group", "public.example.com", "fixture-repository-token", "research", false, true},
			} {
				gitToken.Store(&tc.token)
				repo := "https://" + tc.host + "/alice/demo.git"
				commit := strings.Repeat("a", 40)
				args := map[string]any{"name": tc.name, "flavor": "cpu-small", "image": "pytorch-cpu"}
				if tc.group != "" {
					args["group"] = tc.group
				}
				if tool == "submit_job" {
					args["git"] = api.GitContext{RepoURL: repo, CommitSHA: commit}
					args["command"] = []string{"true"}
				} else {
					args["repo_url"], args["commit"] = repo, commit
					args["steps"] = []api.WorkflowStep{{Name: "check", Command: []string{"true"}}}
				}
				result, err := aliceSession.CallTool(t.Context(), &sdk.CallToolParams{Name: tool, Arguments: args})
				raw, _ := json.Marshal(result)
				if strings.Contains(string(raw), "fixture-repository-token") {
					t.Fatal("repository credential appeared in tool result")
				}
				if err != nil || result.IsError != tc.wantError {
					t.Fatalf("%s: result %s, error %v", tc.name, raw, err)
				}
				secrets := client.CoreV1().Secrets(alice.Namespace)
				items, err := secrets.List(t.Context(), meta.ListOptions{})
				if err != nil {
					t.Fatal(err)
				}
				found := 0
				for _, item := range items.Items {
					if len(item.Data["token"]) == 0 {
						continue
					}
					found++
					if string(item.Data["token"]) != tc.token || string(item.Data["username"]) != "fixture-git-user" {
						t.Fatal("unexpected Git credential")
					}
					if err := secrets.Delete(t.Context(), item.Name, meta.DeleteOptions{}); err != nil {
						t.Fatal(err)
					}
				}
				if (found == 1) != tc.wantSecret || found > 1 {
					t.Fatalf("%s: got %d Git credential Secrets, want credential %v", tc.name, found, tc.wantSecret)
				}
				if tc.wantError || tool != "submit_job" {
					return
				}
				created, err := dyn.Resource(k8s.JobSets).Namespace(alice.Namespace).Get(t.Context(), tc.name, meta.GetOptions{})
				if err != nil {
					t.Fatal(err)
				}
				if queue := created.GetLabels()["kueue.x-k8s.io/queue-name"]; queue != config.QueueName("lab") {
					t.Fatalf("%s: queued through %q, want the group queue %q", tc.name, queue, config.QueueName("lab"))
				}
			}
		})
	}
	t.Run("API token", func(t *testing.T) {
		raw, hash, err := auth.NewAPIToken()
		if err != nil {
			t.Fatal(err)
		}
		record, err := db.CreateAPIToken(t.Context(), api.APIToken{TenantID: alice.ID, Name: "agent",
			Scope: []string{api.ScopeMCP, api.ScopeReadREST}, ExpiresAt: time.Now().Add(time.Hour)}, hash, alice.Username)
		if err != nil {
			t.Fatal(err)
		}
		pat := session(raw)
		emptyGitToken := ""
		gitToken.Store(&emptyGitToken)
		args := map[string]any{"name": "pat-job", "flavor": "cpu-small", "image": "pytorch-cpu",
			"git":     api.GitContext{RepoURL: "https://private.example.com/alice/demo.git", CommitSHA: strings.Repeat("a", 40)},
			"command": []string{"true"}}
		if got := call(pat, "submit_job", args); strings.Contains(got, raw) {
			t.Fatal("PAT appeared in the submission result")
		}
		secrets, err := client.CoreV1().Secrets(alice.Namespace).List(t.Context(), meta.ListOptions{})
		if err != nil {
			t.Fatal(err)
		}
		for _, secret := range secrets.Items {
			if string(secret.Data["token"]) == raw {
				t.Fatal("PAT was used as a repository credential")
			}
		}
		if got := call(pat, "list_groups", nil); !strings.Contains(got, "lab") {
			t.Fatalf("missing group: %s", got)
		}
		list, err := pat.ListTools(t.Context(), nil)
		if err != nil || !slices.ContainsFunc(list.Tools, func(tool *sdk.Tool) bool { return tool.Name == "list_secrets" }) {
			t.Fatalf("PAT tool discovery: %v, %v", list, err)
		}
		for _, name := range []string{"set_default_group", "list_storage_sources"} {
			if !slices.ContainsFunc(list.Tools, func(tool *sdk.Tool) bool { return tool.Name == name }) {
				t.Fatalf("PAT tool discovery lacks %s", name)
			}
		}
		if got := call(pat, "set_default_group", map[string]any{"group": "lab"}); !strings.Contains(got, `"status":"default"`) {
			t.Fatalf("set_default_group = %s", got)
		}
		if got := call(pat, "list_storage_sources", nil); got != `{"items":[]}` {
			t.Fatalf("list_storage_sources = %s", got)
		}
		// The read tools later cards added are discoverable under the same read scope, and
		// the deliberate policy reversal admits exec_in_devpod and list_secrets.
		for _, name := range []string{"get_artifact", "save_job_artifact", "retry_archive_recovery",
			"get_export", "wait_for_devpod", "get_billing_ledger", "get_billing_usage",
			"get_job_training_metrics"} {
			if !slices.ContainsFunc(list.Tools, func(tool *sdk.Tool) bool { return tool.Name == name }) {
				t.Fatalf("PAT tool discovery lacks %s", name)
			}
		}
		if !slices.ContainsFunc(list.Tools, func(tool *sdk.Tool) bool { return tool.Name == "exec_in_devpod" }) {
			t.Fatal("PAT tool discovery lacks exec_in_devpod")
		}
		if result, err := pat.CallTool(t.Context(), &sdk.CallToolParams{Name: "list_secrets"}); err != nil || result.IsError {
			t.Fatalf("PAT list_secrets call = %v, %v", result, err)
		}
		groups := func(want string) {
			t.Helper()
			req := httptest.NewRequest("GET", "/api/v1/groups", nil)
			req.Header.Set("Authorization", "Bearer "+raw)
			checkRequest(t, handler, req, 200, want)
		}
		groups("lab")
		if err := db.RemoveGroupMember(t.Context(), api.UserInfo{Role: "admin"}, "lab", alice.ID); err != nil {
			t.Fatal(err)
		}
		groups("[]")
		if got := call(pat, "list_groups", nil); got != `{"items":[]}` {
			t.Fatalf("removed group still visible: %s", got)
		}
		args["name"], args["group"] = "removed-group", "lab"
		if result, err := pat.CallTool(t.Context(), &sdk.CallToolParams{Name: "submit_job", Arguments: args}); err != nil || !result.IsError {
			t.Fatalf("submission to removed group: %v, %v", result, err)
		}
		if err := db.RevokeAPIToken(t.Context(), alice.ID, record.ID, alice.Username); err != nil {
			t.Fatal(err)
		}
		if _, err := pat.CallTool(t.Context(), &sdk.CallToolParams{Name: "whoami"}); err == nil {
			t.Fatal("existing MCP client accepted revoked PAT")
		}
	})
}

type remoteFixtureTransport struct {
	handler  http.Handler
	token    string
	gitToken *atomic.Pointer[string]
}

func (t remoteFixtureTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+t.token)
	if t.gitToken != nil {
		if token := t.gitToken.Load(); token != nil && *token != "" {
			r.Header.Set("X-Heph-Git-Token", *token)
			r.Header.Set("X-Heph-Git-Username", "fixture-git-user")
		}
	}
	w := httptest.NewRecorder()
	t.handler.ServeHTTP(w, r)
	return w.Result(), nil
}

func TestRemoteMCPReadsUnderTheNamedGroup(t *testing.T) {
	cfg, err := config.Load("../../configs/server.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Datasets = []config.Dataset{{DatasetInfo: api.DatasetInfo{Name: "open", MountPath: "/data/open"},
		PVCName: "dataset-open", StorageClass: "shared-readonly", AllowedGroups: []string{"*"}}}
	cfg.Auth.DevStaticTokens = map[string]string{"alice-token": "alice"}
	verifier, err := auth.NewStaticVerifier(cfg.Auth)
	if err != nil {
		t.Fatal(err)
	}
	db := phase4Store(t)
	ctx := t.Context()
	alice := joinGroup(t, db, "alice", "lab")
	platform := api.UserInfo{Role: "admin"}
	if _, err := db.CreateGroup(ctx, api.CreateGroupRequest{DisplayName: "research"}, "admin"); err != nil {
		t.Fatal(err)
	}
	if err := db.SetGroupMember(ctx, platform, "research", alice.ID, "member"); err != nil {
		t.Fatal(err)
	}
	// Research may mount no dataset, so what a read returns tells the groups apart.
	if err := db.UpdateGroup(ctx, "research", api.GroupPatch{AllowedDatasets: ptr.To([]string{})}, "admin"); err != nil {
		t.Fatal(err)
	}
	artifact, _, err := db.CreateArtifact(ctx, alice.ID, "alice", "dataset", "data", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	client := fake.NewSimpleClientset()
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		k8s.JobSets: "JobSetList", k8s.Workflows: "WorkflowList",
		{Group: "kueue.x-k8s.io", Version: "v1beta1", Resource: "clusterqueues"}: "ClusterQueueList",
	}, &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "kueue.x-k8s.io/v1beta1", "kind": "ClusterQueue", "metadata": map[string]any{"name": cfg.Tenant.DefaultClusterQueue},
	}})
	handler := New(cfg, verifier, tenant.New(client, dyn, cfg), k8s.New(client, dyn, cfg), nil, nil, Options{Store: db})
	// The development tokens and the example queue are fixed, so one session reaches every group of Alice.
	session := sdk.NewClient(&sdk.Implementation{Name: "test"}, nil)
	connected, err := session.Connect(ctx, &sdk.StreamableClientTransport{Endpoint: "http://test/mcp", HTTPClient: &http.Client{
		Transport: remoteFixtureTransport{handler: handler, token: "alice-token"},
	}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = connected.Close() })
	call := func(tool string, args map[string]any) (string, bool) {
		t.Helper()
		result, err := connected.CallTool(ctx, &sdk.CallToolParams{Name: tool, Arguments: args})
		if err != nil || len(result.Content) != 1 {
			t.Fatalf("%s %v: %+v, %v", tool, args, result, err)
		}
		return result.Content[0].(*sdk.TextContent).Text, result.IsError
	}
	for tool, want := range map[string]map[string]string{
		"get_billing_summary": {"": `"group_id":"lab"`, `{"group":"research"}`: `"group_id":"research"`},
		"list_datasets":       {"": `"name":"open"`, `{"group":"research"}`: `{"items":[]}`},
		"list_artifacts":      {"": `"id":"static-open"`, `{"group":"research"}`: `"name":"data"`},
		"get_usage":           {"": `"name":"lq-lab"`, `{"group":"research"}`: `"name":"lq-research"`},
		"get_quota":           {"": `"name":"lq-lab"`, `{"group":"research"}`: `"name":"lq-research"`},
	} {
		for raw, expected := range want {
			args := map[string]any{}
			if raw != "" {
				if err := json.Unmarshal([]byte(raw), &args); err != nil {
					t.Fatal(err)
				}
			}
			if got, failed := call(tool, args); failed || !strings.Contains(got, expected) {
				t.Errorf("%s %s = %q (error %v), want %q", tool, raw, got, failed, expected)
			}
		}
		// A group the caller does not belong to reads as missing, the same as over HTTP.
		if got, failed := call(tool, map[string]any{"group": "ghost"}); !failed || !strings.Contains(got, "group not found") {
			t.Errorf("%s for a group outside the caller's memberships = %q (error %v)", tool, got, failed)
		}
	}

	// The artifact listing is one page of rows with the number of matches, filtered and
	// validated like it is over HTTP. Only the creator changes an artifact's metadata.
	if got, failed := call("list_artifacts", map[string]any{"visibility": "public", "limit": 1}); failed ||
		!strings.Contains(got, `"id":"static-open"`) || !strings.Contains(got, `"total":1`) {
		t.Errorf("list_artifacts = %q (error %v)", got, failed)
	}
	if got, failed := call("list_artifacts", map[string]any{"q": "data"}); failed || !strings.Contains(got, artifact.ID) {
		t.Errorf("list_artifacts by name = %q (error %v)", got, failed)
	}
	if got, failed := call("list_artifacts", map[string]any{"visibility": "hidden"}); !failed || !strings.Contains(got, "visibility must be") {
		t.Errorf("list_artifacts with an unknown visibility = %q (error %v)", got, failed)
	}
	if got, failed := call("update_artifact", map[string]any{"id": artifact.ID, "tags": []any{"NLP"}}); failed ||
		!strings.Contains(got, `"tags":["nlp"]`) {
		t.Errorf("update_artifact = %q (error %v)", got, failed)
	}

	// The default group is the caller's on the server, so every client of the caller shares it.
	// Each membership names the group as its members see it, next to the ID that addresses it.
	assertMemberships := func(t *testing.T, groups string, labDefault, researchDefault bool) {
		t.Helper()
		var payload struct {
			Items []api.GroupMembership `json:"items"`
		}
		if err := json.Unmarshal([]byte(groups), &payload); err != nil {
			t.Fatalf("list_groups %q: %v", groups, err)
		}
		if len(payload.Items) != 2 || payload.Items[0].ID != "lab" || payload.Items[1].ID != "research" {
			t.Fatalf("list_groups = %+v", payload.Items)
		}
		if payload.Items[0].Default != labDefault || payload.Items[1].Default != researchDefault {
			t.Fatalf("list_groups defaults = %+v, want lab %v, research %v", payload.Items, labDefault, researchDefault)
		}
	}
	groups, failed := call("list_groups", nil)
	if failed {
		t.Fatalf("list_groups failed: %q", groups)
	}
	assertMemberships(t, groups, true, false)
	if got, failed := call("set_default_group", map[string]any{"group": "research"}); failed || got != `{"group":"research","status":"default"}` {
		t.Errorf("set_default_group = %q (error %v)", got, failed)
	}
	groups, failed = call("list_groups", nil)
	if failed {
		t.Fatalf("list_groups failed: %q", groups)
	}
	assertMemberships(t, groups, false, true)
	if got, failed := call("set_default_group", map[string]any{"group": "ghost"}); !failed || !strings.Contains(got, "group not found") {
		t.Errorf("set_default_group for a group outside the caller's memberships = %q (error %v)", got, failed)
	}
	// The tool schema makes the group a required argument.
	if _, err := connected.CallTool(ctx, &sdk.CallToolParams{Name: "set_default_group", Arguments: map[string]any{}}); err == nil ||
		!strings.Contains(err.Error(), `"group"`) {
		t.Errorf("set_default_group without a group returned %v, want a rejected call", err)
	}
}
