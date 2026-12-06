package server

import (
	"database/sql"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/auth"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/k8s"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/storage"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/store"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/tenant"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"k8s.io/apimachinery/pkg/runtime"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
)

// A failing store read answers an error, not an empty success: with the ledger table gone the
// ledger read fails while the usage read still answers, and with the rate card gone the usage
// read fails too — each through its own error arm.
func TestScratchStat(t *testing.T) {
	stub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", `"stub-etag"`)
		w.Header().Set("Content-Length", "8")
		w.Header().Set("Last-Modified", time.Now().UTC().Format(http.TimeFormat))
		w.WriteHeader(http.StatusOK)
	}))
	defer stub.Close()
	cfgObj := config.ObjectStorage{Enabled: true, Endpoint: stub.URL, PublicEndpoint: stub.URL, Bucket: "hephaestus", AccessKey: "test", SecretKey: "test"}
	s3client, err := storage.New(cfgObj)
	if err != nil {
		t.Fatal(err)
	}
	obj, err := s3client.StatArtifactUpload(t.Context(), "u-alice", "scratch", 8)
	if err != nil || obj.ETag != "stub-etag" || obj.Size != 8 {
		t.Fatalf("stat = %+v, %v", obj, err)
	}
}

func TestMCPBillingReadsReportStoreErrors(t *testing.T) {
	dsn := filepath.Join(t.TempDir(), "billing-fail.db")
	ctx := t.Context()
	db, err := store.Open(ctx, "sqlite", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	alice, err := db.UpsertIdentity(ctx, api.UserInfo{Issuer: "heph:dev-static", Subject: "alice", Username: "alice"}, true, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.CreateGroup(ctx, api.CreateGroupRequest{DisplayName: "lab"}, "admin"); err != nil {
		t.Fatal(err)
	}
	if err := db.SetGroupMember(ctx, api.UserInfo{Role: "admin"}, "lab", alice.ID, "member"); err != nil {
		t.Fatal(err)
	}
	if err := db.SetDefaultGroup(ctx, alice.ID, "lab"); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load("../../configs/server.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Auth.DevStaticTokens = map[string]string{"alice-token": "alice"}
	verifier, err := auth.NewStaticVerifier(cfg.Auth)
	if err != nil {
		t.Fatal(err)
	}
	client := fake.NewSimpleClientset()
	dyn := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme())
	handler := New(cfg, verifier, tenant.New(client, dyn, cfg), k8s.New(client, dyn, cfg), nil, nil, Options{Store: db})
	var gitToken atomic.Pointer[string]
	session, err := sdk.NewClient(&sdk.Implementation{Name: "test"}, nil).Connect(ctx,
		&sdk.StreamableClientTransport{Endpoint: "http://test/mcp", HTTPClient: &http.Client{
			Transport: remoteFixtureTransport{handler: handler, token: "alice-token", gitToken: &gitToken},
		}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	call := func(name string, args map[string]any) (string, bool) {
		t.Helper()
		result, err := session.CallTool(ctx, &sdk.CallToolParams{Name: name, Arguments: args})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		return result.Content[0].(*sdk.TextContent).Text, result.IsError
	}

	// Break the ledger table: the ledger read must answer a failure — before the fix its
	// error was swallowed and the tool answered an empty success. The usage read still
	// succeeds, so the failure comes from the ledger's own error arm.
	raw, err := sql.Open("sqlite", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	if _, err := raw.Exec("DROP TABLE ledger_entries"); err != nil {
		t.Fatal(err)
	}
	if got, failed := call("get_billing_ledger", map[string]any{"group": "lab"}); !failed {
		t.Fatalf("get_billing_ledger = %s (error %v), want a failure with the ledger table gone", got, failed)
	}
	if got, failed := call("get_billing_usage", map[string]any{"group": "lab"}); failed || !strings.Contains(got, `"buckets":[]`) {
		t.Fatalf("get_billing_usage = %s (error %v), want an empty success", got, failed)
	}

	// Now break the rate card: the usage read fails through its own error arm as well.
	if _, err := raw.Exec("DROP TABLE rate_card_versions"); err != nil {
		t.Fatal(err)
	}
	if got, failed := call("get_billing_usage", map[string]any{"group": "lab"}); !failed {
		t.Fatalf("get_billing_usage answered a success while the rate card was gone: %s", got)
	}
}
