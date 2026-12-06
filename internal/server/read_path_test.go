package server

// The read path tests count Kubernetes API actions to prove which requests reconcile the tenant
// namespace: catalog reads never do, cached reads do once per TTL, and mutations always do.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/auth"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/k8s"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/store"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/tenant"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	core "k8s.io/api/core/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
	clienttesting "k8s.io/client-go/testing"
)

// ensureResources are the resources EnsureTenant reconciles. Actions on anything else belong to
// the endpoint handler itself, not to the namespace reconciliation.
var ensureResources = map[string]bool{
	"namespaces": true, "persistentvolumeclaims": true, "persistentvolumes": true,
	"resourcequotas": true, "networkpolicies": true, "localqueues": true, "clusterqueues": true,
}

// countingRig wires a server against a fake cluster whose every action is logged by resource.
type countingRig struct {
	handler http.Handler
	db      *store.Store
	client  *fake.Clientset
	dyn     *dynamicfake.FakeDynamicClient
	mu      sync.Mutex
	log     []string
}

func newRig(t *testing.T, cfg *config.Config, client *fake.Clientset, dyn *dynamicfake.FakeDynamicClient, ttl time.Duration) *countingRig {
	t.Helper()
	v, err := auth.NewStaticVerifier(cfg.Auth)
	if err != nil {
		t.Fatal(err)
	}
	db := phase4Store(t)
	options := Options{Store: db, EnsureTTL: ttl}
	h := New(cfg, v, tenant.New(client, dyn, cfg), k8s.New(client, dyn, cfg), nil, nil, options)
	rig := &countingRig{handler: h, db: db, client: client, dyn: dyn}
	count := func(action clienttesting.Action) (bool, runtime.Object, error) {
		rig.mu.Lock()
		rig.log = append(rig.log, action.GetResource().Resource)
		rig.mu.Unlock()
		return false, nil, nil
	}
	client.PrependReactor("*", "*", count)
	dyn.PrependReactor("*", "*", count)
	return rig
}

func rig(t *testing.T, ttl time.Duration) *countingRig {
	t.Helper()
	cfg, err := config.Load("../../configs/server.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Auth.DevStaticTokens = map[string]string{"alice-token": "alice", "admin-token": "admin"}
	cfg.Auth.AdminUsernames = []string{"admin"}
	client := fake.NewSimpleClientset()
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		k8s.JobSets: "JobSetList",
		tenant.KueueResource(cfg.Tenant.KueueAPIVersion, "clusterqueues"): "ClusterQueueList",
		tenant.KueueResource(cfg.Tenant.KueueAPIVersion, "localqueues"):   "LocalQueueList",
		tenant.KueueResource(cfg.Tenant.KueueAPIVersion, "workloads"):     "WorkloadList",
	})
	return newRig(t, cfg, client, dyn, ttl)
}

func (rig *countingRig) call(t *testing.T, method, path, token, body string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	rig.handler.ServeHTTP(w, r)
	return w
}

// measure resets the log, serves the request and reports how many of the request's Kubernetes
// actions were reconciliations and how many it made in total.
func (rig *countingRig) measure(t *testing.T, method, path, token, body string) (*httptest.ResponseRecorder, int, int) {
	t.Helper()
	rig.mu.Lock()
	rig.log = nil
	rig.mu.Unlock()
	w := rig.call(t, method, path, token, body)
	return w, rig.ensureCount(), rig.total()
}

func (rig *countingRig) total() int {
	rig.mu.Lock()
	defer rig.mu.Unlock()
	return len(rig.log)
}

func (rig *countingRig) ensureCount() int {
	rig.mu.Lock()
	defer rig.mu.Unlock()
	count := 0
	for _, resource := range rig.log {
		if ensureResources[resource] {
			count++
		}
	}
	return count
}

func TestCatalogReadsNeverReconcile(t *testing.T) {
	rig := rig(t, 0)
	joinGroup(t, rig.db, "alice", "lab")
	for _, path := range []string{"/api/v1/flavors", "/api/v1/images", "/api/v1/datasets", "/api/v1/storage-classes"} {
		w, ensure, total := rig.measure(t, http.MethodGet, path, "alice-token", "")
		if w.Code != http.StatusOK {
			t.Fatalf("GET %s = %d: %s", path, w.Code, w.Body)
		}
		if ensure != 0 || total != 0 {
			t.Fatalf("GET %s made %d reconciliation calls (%d total), want 0", path, ensure, total)
		}
	}
}

func TestCatalogReadsRefuseInactiveTenants(t *testing.T) {
	rig := rig(t, 0)
	joinGroup(t, rig.db, "alice", "lab")
	w := rig.call(t, http.MethodGet, "/api/v1/admin/tenants", "admin-token", "")
	var listing struct {
		Tenants []api.AdminTenantInfo
	}
	if err := json.Unmarshal(w.Body.Bytes(), &listing); err != nil || len(listing.Tenants) == 0 {
		t.Fatalf("admin tenants = %d %s: %v", w.Code, w.Body, err)
	}
	var id string
	for _, candidate := range listing.Tenants {
		if candidate.Username == "alice" {
			id = candidate.ID
		}
	}
	if id == "" {
		t.Fatalf("alice missing from the tenant listing: %s", w.Body)
	}
	if w := rig.call(t, http.MethodPatch, "/api/v1/admin/tenants/"+id, "admin-token", `{"status":"suspended"}`); w.Code != http.StatusOK {
		t.Fatalf("suspend = %d: %s", w.Code, w.Body)
	}
	w, ensure, total := rig.measure(t, http.MethodGet, "/api/v1/flavors", "alice-token", "")
	if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "TENANT_SUSPENDED") {
		t.Fatalf("suspended catalog read = %d %s, want 403 TENANT_SUSPENDED", w.Code, w.Body)
	}
	if ensure != 0 || total != 0 {
		t.Fatalf("refused catalog read made %d reconciliation calls (%d total), want 0", ensure, total)
	}
}

func TestReadCacheServesNamespaceReads(t *testing.T) {
	rig := rig(t, time.Minute)
	joinGroup(t, rig.db, "alice", "lab")
	seedJob(t, rig, "alice-job")
	cold, coldEnsure, coldTotal := rig.measure(t, http.MethodGet, "/api/v1/jobs", "alice-token", "")
	if cold.Code != http.StatusOK || coldEnsure == 0 || coldTotal <= coldEnsure {
		t.Fatalf("first GET = %d with %d reconciliation calls of %d total", cold.Code, coldEnsure, coldTotal)
	}
	warm, warmEnsure, warmTotal := rig.measure(t, http.MethodGet, "/api/v1/jobs", "alice-token", "")
	if warm.Code != http.StatusOK || warm.Body.String() != cold.Body.String() {
		t.Fatalf("second GET = %d %s, want %d %s", warm.Code, warm.Body, cold.Code, cold.Body)
	}
	if warmEnsure != 0 || warmTotal >= coldTotal {
		t.Fatalf("warm GET made %d reconciliation calls of %d total, want 0 reconciliation and fewer calls than the cold %d", warmEnsure, warmTotal, coldTotal)
	}
}

func TestReadCacheExpires(t *testing.T) {
	rig := rig(t, 40*time.Millisecond)
	joinGroup(t, rig.db, "alice", "lab")
	seedJob(t, rig, "alice-job")
	if _, ensure, _ := rig.measure(t, http.MethodGet, "/api/v1/jobs", "alice-token", ""); ensure == 0 {
		t.Fatal("cold GET performed no reconciliation")
	}
	time.Sleep(150 * time.Millisecond)
	if _, ensure, _ := rig.measure(t, http.MethodGet, "/api/v1/jobs", "alice-token", ""); ensure == 0 {
		t.Fatal("GET after the TTL was served from the expired cache")
	}
}

func TestConcurrentReadsShareOneEnsure(t *testing.T) {
	solo := rig(t, 0)
	joinGroup(t, solo.db, "alice", "lab")
	seedJob(t, solo, "alice-job")
	if _, ensure, _ := solo.measure(t, http.MethodGet, "/api/v1/jobs", "alice-token", ""); ensure == 0 {
		t.Fatal("solo GET performed no reconciliation")
	}
	cold := solo.ensureCount()

	rig := rig(t, 0)
	joinGroup(t, rig.db, "alice", "lab")
	seedJob(t, rig, "alice-job")
	const readers = 8
	start := make(chan struct{})
	results := make([]*httptest.ResponseRecorder, readers)
	var waits sync.WaitGroup
	for i := 0; i < readers; i++ {
		waits.Add(1)
		go func(i int) {
			defer waits.Done()
			<-start
			r := httptest.NewRequest(http.MethodGet, "/api/v1/jobs", nil)
			r.Header.Set("Authorization", "Bearer alice-token")
			w := httptest.NewRecorder()
			rig.handler.ServeHTTP(w, r)
			results[i] = w
		}(i)
	}
	close(start)
	waits.Wait()
	for i, w := range results {
		if w.Code != http.StatusOK {
			t.Fatalf("reader %d = %d: %s", i, w.Code, w.Body)
		}
	}
	if ensure := rig.ensureCount(); ensure != cold {
		t.Fatalf("%d concurrent first reads reconciled %d times, want the single cold read's %d", readers, ensure, cold)
	}
}

func TestSubmitRejectsUnknownKindField(t *testing.T) {
	rig := rig(t, time.Minute)
	joinGroup(t, rig.db, "alice", "lab")
	body := `{"name":"new-job","kind":"job","flavor":"cpu-small","image":"pytorch-cpu","command":["true"],"git":{"repo_url":"https://github.com/org/repo.git","commit_sha":"` + strings.Repeat("a", 40) + `"}}`
	w := rig.call(t, http.MethodPost, "/api/v1/jobs", "alice-token", body)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), `unknown field \"kind\"`) {
		t.Fatalf("POST with kind = %d: %s", w.Code, w.Body)
	}
}

func TestMutationsAlwaysEnsure(t *testing.T) {
	rig := rig(t, time.Minute)
	joinGroup(t, rig.db, "alice", "lab")
	seedJob(t, rig, "alice-job")
	if _, ensure, _ := rig.measure(t, http.MethodGet, "/api/v1/jobs", "alice-token", ""); ensure == 0 {
		t.Fatal("cold GET performed no reconciliation")
	}
	if _, warmEnsure, _ := rig.measure(t, http.MethodGet, "/api/v1/jobs", "alice-token", ""); warmEnsure != 0 {
		t.Fatalf("warm GET reconciled %d times, want 0", warmEnsure)
	}
	// A mutation bypasses the warm cache and reconciles again.
	w, ensure, _ := rig.measure(t, http.MethodDelete, "/api/v1/jobs/alice-job", "alice-token", "")
	if w.Code != http.StatusNoContent {
		t.Fatalf("DELETE = %d: %s", w.Code, w.Body)
	}
	if ensure == 0 {
		t.Fatal("DELETE was served from the cache instead of reconciling")
	}
	// The mutation wrote no cache entry: the next read is still served warm.
	if _, warmEnsure, _ := rig.measure(t, http.MethodGet, "/api/v1/jobs", "alice-token", ""); warmEnsure != 0 {
		t.Fatalf("GET after the mutation reconciled %d times, want 0", warmEnsure)
	}
}

// A reconciliation that panics must not take the process down: the shared flight recovers,
// every waiter sees the usual unavailable error, and the next request retries the reconcile.
func TestEnsureFlightRecoversPanics(t *testing.T) {
	cfg, err := config.Load("../../configs/server.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Auth.DevStaticTokens = map[string]string{"alice-token": "alice"}
	// The first namespace read explodes inside the reconciliation.
	var panicked bool
	client := fake.NewSimpleClientset()
	client.PrependReactor("get", "namespaces", func(action clienttesting.Action) (bool, runtime.Object, error) {
		if !panicked {
			panicked = true
			panic("reconciler exploded")
		}
		return false, nil, nil
	})
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		k8s.JobSets: "JobSetList",
	})
	rig := newRig(t, cfg, client, dyn, 0)
	w, ensure, _ := rig.measure(t, http.MethodGet, "/api/v1/jobs", "alice-token", "")
	if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "UNAVAILABLE") {
		t.Fatalf("GET against a panicking reconciler = %d %s, want 503 UNAVAILABLE", w.Code, w.Body)
	}
	if ensure == 0 {
		t.Fatal("panicking reconciliation made no Kubernetes calls")
	}
	w, retry, _ := rig.measure(t, http.MethodGet, "/api/v1/jobs", "alice-token", "")
	if w.Code != http.StatusOK {
		t.Fatalf("GET after the panic = %d %s, want the retried reconciliation to succeed", w.Code, w.Body)
	}
	if retry == 0 {
		t.Fatal("the request after the panic was served from a cache entry the panic left behind")
	}
}

func TestFailedEnsureIsNotCached(t *testing.T) {
	cfg, err := config.Load("../../configs/server.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Auth.DevStaticTokens = map[string]string{"alice-token": "alice"}
	// A namespace labelled for another tenant makes every reconciliation fail.
	client := fake.NewSimpleClientset(&core.Namespace{ObjectMeta: meta.ObjectMeta{Name: "u-alice",
		Labels: map[string]string{tenant.TenantLabel: "bob"}}})
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		k8s.JobSets: "JobSetList",
	})
	rig := newRig(t, cfg, client, dyn, 0)
	request := func() (*httptest.ResponseRecorder, int) {
		w, ensure, _ := rig.measure(t, http.MethodGet, "/api/v1/jobs", "alice-token", "")
		return w, ensure
	}
	w, first := request()
	if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "UNAVAILABLE") {
		t.Fatalf("GET against a foreign namespace = %d %s, want 503 UNAVAILABLE", w.Code, w.Body)
	}
	if first == 0 {
		t.Fatal("failed reconciliation made no Kubernetes calls")
	}
	w, second := request()
	if w.Code != http.StatusServiceUnavailable || second != first {
		t.Fatalf("retry after failure made %d calls (status %d), want the attempt repeated with %d", second, w.Code, first)
	}
}

// seedJob plants a finished JobSet so a GET /api/v1/jobs listing has a stable body.
func seedJob(t *testing.T, rig *countingRig, name string) {
	t.Helper()
	set := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "jobset.x-k8s.io/v1alpha2", "kind": "JobSet"}}
	set.SetName(name)
	set.SetNamespace("u-alice")
	set.SetUID(types.UID(name))
	set.SetLabels(map[string]string{"next-hephaestus.io/flavor": "cpu-small", "next-hephaestus.io/group": "lab"})
	if _, err := rig.dyn.Resource(k8s.JobSets).Namespace("u-alice").Create(t.Context(), set, meta.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
}
