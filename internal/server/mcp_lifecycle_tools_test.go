package server

import (
	"encoding/json"
	"net/http"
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
	"k8s.io/apimachinery/pkg/runtime"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
)

// The lifecycle tools mirror their REST routes: unpublish retires approved versions, a version
// delete only takes a removable one, and a cancel distinguishes a finished export from a live one.
func TestMCPLifecycleTools(t *testing.T) {
	cfg, err := config.Load("../../configs/server.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Web.PublicURL = "https://heph.example.com"
	cfg.Auth.IssuerURL = "https://identity.example.com"
	cfg.Tenant.AutoApprove = true
	cfg.StoragePool.SharedStorageClass = "juicefs-sc"
	cfg.Auth.DevStaticTokens = map[string]string{"alice-token": "alice"}
	verifier, err := auth.NewStaticVerifier(cfg.Auth)
	if err != nil {
		t.Fatal(err)
	}
	db := phase4Store(t)
	alice, err := db.UpsertIdentity(t.Context(), api.UserInfo{Issuer: "heph:dev-static", Subject: "alice", Username: "alice"}, true, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.CreateGroup(t.Context(), api.CreateGroupRequest{DisplayName: "lab"}, "admin"); err != nil {
		t.Fatal(err)
	}
	if err := db.SetGroupMember(t.Context(), api.UserInfo{Role: "admin"}, "lab", alice.ID, "member"); err != nil {
		t.Fatal(err)
	}
	if err := db.SetDefaultGroup(t.Context(), alice.ID, "lab"); err != nil {
		t.Fatal(err)
	}
	client := fake.NewSimpleClientset()
	dyn := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme())
	handler := New(cfg, verifier, tenant.New(client, dyn, cfg), k8s.New(client, dyn, cfg), nil, nil, Options{Store: db})

	var gitToken atomic.Pointer[string]
	session, err := sdk.NewClient(&sdk.Implementation{Name: "test"}, nil).Connect(t.Context(),
		&sdk.StreamableClientTransport{Endpoint: "http://test/mcp", HTTPClient: &http.Client{
			Transport: remoteFixtureTransport{handler: handler, token: "alice-token", gitToken: &gitToken},
		}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()

	call := func(name string, args map[string]any) (string, bool) {
		t.Helper()
		result, err := session.CallTool(t.Context(), &sdk.CallToolParams{Name: name, Arguments: args})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		return result.Content[0].(*sdk.TextContent).Text, result.IsError
	}

	created, failed := call("create_artifact", map[string]any{"name": "birds", "type": "dataset"})
	if failed {
		t.Fatalf("create_artifact = %s", created)
	}
	var made api.Artifact
	if err := json.Unmarshal([]byte(created), &made); err != nil || made.ID == "" {
		t.Fatalf("create_artifact text %q: %v", created, err)
	}
	version, failed := call("new_artifact_version", map[string]any{"id": made.ID})
	if failed || !strings.Contains(version, `"status":"private"`) {
		t.Fatalf("new_artifact_version = %s (error %v)", version, failed)
	}
	var v api.ArtifactVersion
	if err := json.Unmarshal([]byte(version), &v); err != nil || v.ID == "" {
		t.Fatalf("new_artifact_version text %q: %v", version, err)
	}
	// Approve the version the way the copy Job finishes, through the store the handler uses.
	pending, err := db.RequestPublication(t.Context(), alice.ID, made.ID, 1, false, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.FinishArtifactCopy(t.Context(), pending.ID, 1, true, 0); err != nil {
		t.Fatal(err)
	}
	if got, failed := call("unpublish_artifact", map[string]any{"id": made.ID}); failed || !strings.Contains(got, `"unpublished":true`) {
		t.Fatalf("unpublish_artifact = %s (error %v)", got, failed)
	}
	if got, failed := call("get_artifact", map[string]any{"id": made.ID}); failed || !strings.Contains(got, `"status":"private"`) {
		t.Fatalf("get_artifact after unpublish = %s (error %v)", got, failed)
	}
	if got, failed := call("delete_artifact_version", map[string]any{"id": made.ID, "version": 1}); failed || !strings.Contains(got, `"deleted":true`) {
		t.Fatalf("delete_artifact_version = %s (error %v)", got, failed)
	}
	if got, failed := call("delete_artifact_version", map[string]any{"id": made.ID, "version": 1}); !failed || !strings.Contains(got, "CONFLICT") {
		t.Fatalf("second version delete = %s (error %v), want CONFLICT", got, failed)
	}

	// Cancel answers ok for a queued export and CONFLICT once it is finished or canceled.
	if err := db.AddExport(t.Context(), api.DataExport{ID: "mcp-live", TenantID: alice.ID, SourceType: "workspace",
		SourceName: cfg.Tenant.Workspace.Name, Destination: "s3://bucket/runs", CreatedAt: time.Now(), UpdatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if err := db.AddExport(t.Context(), api.DataExport{ID: "mcp-done", TenantID: alice.ID, SourceType: "workspace",
		SourceName: cfg.Tenant.Workspace.Name, Destination: "s3://bucket/runs", CreatedAt: time.Now(), UpdatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.CancelExport(t.Context(), alice.ID, "mcp-done"); err != nil {
		t.Fatal(err)
	}
	if got, failed := call("cancel_export", map[string]any{"id": "mcp-live"}); failed || !strings.Contains(got, `"status":"canceled"`) {
		t.Fatalf("cancel_export = %s (error %v)", got, failed)
	}
	if got, failed := call("cancel_export", map[string]any{"id": "mcp-done"}); !failed || !strings.Contains(got, "CONFLICT") {
		t.Fatalf("cancel of a finished export = %s (error %v), want CONFLICT", got, failed)
	}
	if got, failed := call("cancel_export", map[string]any{"id": "mcp-missing"}); !failed || !strings.Contains(got, "NOT_FOUND") {
		t.Fatalf("cancel of a missing export = %s (error %v), want NOT_FOUND", got, failed)
	}
}
