package server

// The MCP read-path tests pin that remote tools follow the same reconciliation policy as the
// HTTP API: catalog reads skip the ensure but keep the tenant status check, namespace-scoped
// reads share the ensure cache with HTTP, and every mutation reconciles synchronously.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/auth"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/k8s"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/tenant"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
	clienttesting "k8s.io/client-go/testing"
)

func TestMCPCatalogAndCachePolicy(t *testing.T) {
	cfg, err := config.Load("../../configs/server.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Auth.DevStaticTokens = map[string]string{"alice-token": "alice", "admin-token": "admin"}
	cfg.Auth.AdminUsernames = []string{"admin"}
	verifier, err := auth.NewStaticVerifier(cfg.Auth)
	if err != nil {
		t.Fatal(err)
	}
	var actions []string
	client := fake.NewSimpleClientset()
	client.PrependReactor("*", "*", func(action clienttesting.Action) (bool, runtime.Object, error) {
		actions = append(actions, action.GetResource().Resource)
		return false, nil, nil
	})
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		k8s.JobSets: "JobSetList",
		tenant.KueueResource(cfg.Tenant.KueueAPIVersion, "clusterqueues"): "ClusterQueueList",
		tenant.KueueResource(cfg.Tenant.KueueAPIVersion, "localqueues"):   "LocalQueueList",
	})
	dyn.PrependReactor("*", "*", func(action clienttesting.Action) (bool, runtime.Object, error) {
		actions = append(actions, action.GetResource().Resource)
		return false, nil, nil
	})
	db := phase4Store(t)
	joinGroup(t, db, "alice", "lab")
	handler := New(cfg, verifier, tenant.New(client, dyn, cfg), k8s.New(client, dyn, cfg), nil, nil, Options{Store: db})
	snapshot := func() []string {
		current := actions
		actions = nil
		return current
	}
	ensureCalls := func() int {
		count := 0
		for _, resource := range snapshot() {
			if ensureResources[resource] {
				count++
			}
		}
		return count
	}
	session := sdk.NewClient(&sdk.Implementation{Name: "test"}, nil)
	connected, err := session.Connect(t.Context(), &sdk.StreamableClientTransport{Endpoint: "http://test/mcp", HTTPClient: &http.Client{
		Transport: remoteFixtureTransport{handler: handler, token: "alice-token", gitToken: &atomic.Pointer[string]{}},
	}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = connected.Close() })
	call := func(tool string, args map[string]any) (string, bool) {
		t.Helper()
		result, err := connected.CallTool(t.Context(), &sdk.CallToolParams{Name: tool, Arguments: args})
		if err != nil || len(result.Content) != 1 {
			t.Fatalf("%s %v: %+v, %v", tool, args, result, err)
		}
		return result.Content[0].(*sdk.TextContent).Text, result.IsError
	}
	httpGet := func(path string) string {
		t.Helper()
		r := httptest.NewRequest(http.MethodGet, path, nil)
		r.Header.Set("Authorization", "Bearer alice-token")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("GET %s = %d: %s", path, w.Code, w.Body)
		}
		return strings.TrimSpace(w.Body.String())
	}

	// Catalog tools list configuration the server already holds: no reconciliation at all.
	for _, tool := range []string{"list_flavors", "list_images", "list_datasets"} {
		snapshot()
		if got, failed := call(tool, map[string]any{}); failed {
			t.Fatalf("%s failed: %s", tool, got)
		}
		if calls := ensureCalls(); calls != 0 {
			t.Fatalf("MCP %s reconciled %d times, want 0", tool, calls)
		}
	}

	// A namespace-scoped MCP read shares the cache with HTTP: the first call reconciles, the
	// warm MCP repeat and the HTTP read of the same listing reconcile zero times. List tools
	// wrap their rows in an items object, so the comparison decodes both.
	volumes, failed := call("list_volumes", nil)
	if failed || volumes != `{"items":[]}` {
		t.Fatalf("list_volumes = %q (error %v), want an empty listing", volumes, failed)
	}
	if calls := ensureCalls(); calls == 0 {
		t.Fatal("cold MCP read reconciled zero times")
	}
	snapshot()
	if again, failed := call("list_volumes", nil); failed || again != volumes {
		t.Fatalf("warm MCP read = %q (error %v), want %q", again, failed, volumes)
	}
	// The warm read makes only the volumes listing itself, no reconciliation.
	if actions := snapshot(); len(actions) != 1 || actions[0] != "persistentvolumeclaims" {
		t.Fatalf("warm MCP read actions = %v, want only the volumes listing", actions)
	}
	var mcpVolumes struct {
		Items []api.VolumeInfo `json:"items"`
	}
	if err := json.Unmarshal([]byte(volumes), &mcpVolumes); err != nil {
		t.Fatalf("list_volumes text %q: %v", volumes, err)
	}
	var httpVolumes []api.VolumeInfo
	if err := json.Unmarshal([]byte(httpGet("/api/v1/volumes")), &httpVolumes); err != nil {
		t.Fatalf("HTTP volumes: %v", err)
	}
	if len(mcpVolumes.Items) != len(httpVolumes) {
		t.Fatalf("HTTP volumes = %d entries, want the %d of the MCP listing", len(httpVolumes), len(mcpVolumes.Items))
	}
	if actions := snapshot(); len(actions) != 1 || actions[0] != "persistentvolumeclaims" {
		t.Fatalf("HTTP read after the MCP read actions = %v, want the shared cache to serve it", actions)
	}

	// A mutation always reconciles, on every call.
	for _, name := range []string{"studio", "scratch"} {
		snapshot()
		if got, failed := call("create_volume", map[string]any{"name": name, "size": "1Gi"}); failed {
			t.Fatalf("create_volume failed: %s", got)
		}
		if calls := ensureCalls(); calls == 0 {
			t.Fatal("MCP mutation was served from the cache instead of reconciling")
		}
	}

	// A suspended tenant is refused on a catalog call before anything reconciles.
	var listing struct {
		Tenants []api.AdminTenantInfo
	}
	adminRig := httptest.NewRequest(http.MethodGet, "/api/v1/admin/tenants", nil)
	adminRig.Header.Set("Authorization", "Bearer admin-token")
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, adminRig)
	if err := json.Unmarshal(w.Body.Bytes(), &listing); err != nil || len(listing.Tenants) == 0 {
		t.Fatalf("admin tenants = %d %s: %v", w.Code, w.Body, err)
	}
	var id string
	for _, candidate := range listing.Tenants {
		if candidate.Username == "alice" {
			id = candidate.ID
		}
	}
	suspend := httptest.NewRequest(http.MethodPatch, "/api/v1/admin/tenants/"+id, strings.NewReader(`{"status":"suspended"}`))
	suspend.Header.Set("Authorization", "Bearer admin-token")
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, suspend)
	if w.Code != http.StatusOK {
		t.Fatalf("suspend = %d: %s", w.Code, w.Body)
	}
	snapshot()
	if got, failed := call("list_flavors", map[string]any{}); !failed || !strings.Contains(got, "TENANT_SUSPENDED") {
		t.Fatalf("suspended catalog call = %q (error %v), want TENANT_SUSPENDED", got, failed)
	}
	if calls := ensureCalls(); calls != 0 {
		t.Fatalf("refused catalog call reconciled %d times, want 0", calls)
	}
}
