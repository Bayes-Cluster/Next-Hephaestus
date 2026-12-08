package server

import (
	"context"
	"crypto"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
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
	apps "k8s.io/api/apps/v1"
	core "k8s.io/api/core/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
)

func phase4Store(t *testing.T) *store.Store {
	t.Helper()
	db, err := store.Open(t.Context(), "sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// joinGroup creates a group, adds a development token user to it and selects it as the user's
// default group.
func joinGroup(t *testing.T, db *store.Store, username, group string) api.AdminTenantInfo {
	t.Helper()
	ctx := t.Context()
	u, err := db.UpsertIdentity(ctx, api.UserInfo{Issuer: "heph:dev-static", Subject: username, Username: username}, true, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	platform := api.UserInfo{Role: "admin"}
	if _, err := db.CreateGroup(ctx, api.CreateGroupRequest{DisplayName: group}, "admin"); err != nil {
		t.Fatal(err)
	}
	if err := db.SetGroupMember(ctx, platform, group, u.ID, "member"); err != nil {
		t.Fatal(err)
	}
	if err := db.SetDefaultGroup(ctx, u.ID, group); err != nil {
		t.Fatal(err)
	}
	return u
}

// localQueue is the queue onboarding creates for a group inside a tenant namespace.
func localQueue(version, namespace, group, clusterQueue string) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": version, "kind": "LocalQueue",
		"metadata": map[string]any{"name": config.QueueName(group), "namespace": namespace},
		"spec":     map[string]any{"clusterQueue": clusterQueue},
	}}
}

func TestGroupArtifactAPI(t *testing.T) {
	ctx := t.Context()
	cfg, err := config.Load("../../configs/server.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	cfg.StoragePool.SharedStorageClass = "shared"
	db := phase4Store(t)
	alice := joinGroup(t, db, "alice", "lab")
	bob := joinGroup(t, db, "bob", "other")
	carol := joinGroup(t, db, "carol", "third")
	if err := db.SetGroupMember(ctx, api.UserInfo{Role: "admin"}, "lab", carol.ID, "member"); err != nil {
		t.Fatal(err)
	}
	cfg.Auth.AdminUsernames = []string{"alice", "bob"}
	cfg.Auth.DevStaticTokens = map[string]string{"fixture-alice": "alice", "fixture-bob": "bob"}
	verifier, err := auth.NewStaticVerifier(cfg.Auth)
	if err != nil {
		t.Fatal(err)
	}
	client := fake.NewSimpleClientset()
	dyn := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme())
	h := New(cfg, verifier, tenant.New(client, dyn, cfg), k8s.New(client, dyn, cfg), nil, nil, Options{Store: db})
	post := func(path, user, body string) *http.Request {
		r := httptest.NewRequest("POST", path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer fixture-"+user)
		return r
	}
	const endpoint = "/api/v1/artifacts"
	const body = `{"group_id":"lab","name":"data","type":"dataset"}`
	checkRequest(t, h, post(endpoint, "bob", body), 404, "group not found")
	checkRequest(t, h, post(endpoint, "alice", `{"group":"lab","name":"data","type":"dataset"}`), 400, "group")
	w := checkRequest(t, h, post(endpoint, "alice", body), 201, `"owner":"group/lab"`)
	var a api.Artifact
	if err := json.Unmarshal(w.Body.Bytes(), &a); err != nil || len(a.Versions) != 1 || a.Versions[0].Status != "private" {
		t.Fatalf("create = %+v, %v", a, err)
	}
	// The listing that holds the artifact acts under the group that owns it.
	group := strings.TrimPrefix(a.Owner, "group/")
	checkListing := func(id string, want int) {
		t.Helper()
		items, _, err := db.Artifacts(ctx, id, group, api.ArtifactListOptions{Type: "dataset", Limit: 50})
		if err != nil || len(items) != want {
			t.Fatalf("listing for %s = %+v, %v, want %d", id, items, err, want)
		}
	}
	// Carol is a member of lab (joined above): the approved read rule shows her the group's
	// private, unpublished artifact under its own group.
	checkListing(carol.ID, 1)
	publish := endpoint + "/" + a.ID + "/publish"
	checkRequest(t, h, post(publish, "bob", `{"version":1}`), 409, "artifact is unavailable")
	checkRequest(t, h, post(publish, "alice", `{"version":1}`), 202, `"status":"copying"`)
	if err := db.RemoveGroupMember(ctx, api.UserInfo{Role: "admin"}, "lab", alice.ID); err != nil {
		t.Fatal(err)
	}
	checkRequest(t, h, post(publish, "alice", `{"version":1}`), 409, "artifact is unavailable")
	if err := db.FinishArtifactCopy(ctx, a.Versions[0].ID, 1, true, 0); err != nil {
		t.Fatal(err)
	}
	checkListing(carol.ID, 1)
	checkListing(bob.ID, 0)
}

// TestArtifactBrowseForAdministratorOutsideGroups pins the approvals preview: the platform
// administrator who approves the first publications belongs to no group, and the files of a
// pending version must not answer the group scope's "no default group".
func TestArtifactBrowseForAdministratorOutsideGroups(t *testing.T) {
	ctx := t.Context()
	cfg, err := config.Load("../../configs/server.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Datasets, cfg.Tenant.AutoApprove = nil, false
	cfg.StoragePool.SharedStorageClass = "shared"
	cfg.Auth.AdminUsernames = []string{"admin"}
	cfg.Auth.DevStaticTokens = map[string]string{"fixture-admin": "admin", "fixture-alice": "alice"}
	cfg.Billing = config.Billing{Mode: "prepaid", WebhookSecrets: map[string]string{"fixture": "test-signing-key"}}
	verifier, err := auth.NewStaticVerifier(cfg.Auth)
	if err != nil {
		t.Fatal(err)
	}
	db := phase4Store(t)
	client := fake.NewSimpleClientset()
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		k8s.JobSets: "JobSetList", k8s.Workflows: "WorkflowList",
	})
	h := New(cfg, verifier, tenant.New(client, dyn, cfg), k8s.New(client, dyn, cfg), nil, nil, Options{Store: db})
	alice := joinGroup(t, db, "alice", "lab")
	a, _, err := db.CreateArtifact(ctx, alice.ID, "group/lab", "dataset", "draft", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	v, err := db.AddArtifactVersion(ctx, alice.ID, a.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.RequestPublication(ctx, alice.ID, a.ID, 1, true, false); err != nil {
		t.Fatal(err)
	}
	rctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	req := httptest.NewRequest("GET", "/api/v1/artifact-versions/"+v.ID+"/files", nil).WithContext(rctx)
	req.Header.Set("Authorization", "Bearer fixture-admin")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	// The group scope is skipped for a platform administrator: the transfer behind the preview
	// cannot run against the fake cluster, so the call ends unavailable - anything but the
	// group scope's not-found.
	if w.Code == http.StatusNotFound || strings.Contains(w.Body.String(), "no default group") {
		t.Fatalf("browse as an administrator outside every group = %d %s", w.Code, w.Body)
	}
}

// TestArtifactBrowseForAdministratorInTheGroup pins the other side: an administrator who is a
// member of the group keeps the group's dataset scope, so the static dataset restricted to
// that group is still offered instead of answering not-found.
func TestArtifactBrowseForAdministratorInTheGroup(t *testing.T) {
	ctx := t.Context()
	cfg, err := config.Load("../../configs/server.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Datasets = []config.Dataset{{DatasetInfo: api.DatasetInfo{Name: "data", MountPath: "/data/data"}, PVCName: "data-pvc", AllowedGroups: []string{"lab"}}}
	cfg.Tenant.AutoApprove = false
	cfg.StoragePool.SharedStorageClass = "shared"
	cfg.Auth.AdminUsernames = []string{"admin"}
	cfg.Auth.DevStaticTokens = map[string]string{"fixture-admin": "admin", "fixture-alice": "alice"}
	verifier, err := auth.NewStaticVerifier(cfg.Auth)
	if err != nil {
		t.Fatal(err)
	}
	db := phase4Store(t)
	client := fake.NewSimpleClientset()
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		k8s.JobSets: "JobSetList", k8s.Workflows: "WorkflowList",
	})
	h := New(cfg, verifier, tenant.New(client, dyn, cfg), k8s.New(client, dyn, cfg), nil, nil, Options{Store: db})
	joinGroup(t, db, "alice", "lab")
	admin := joinGroup(t, db, "admin", "lab")
	if err := db.SetGroupMember(ctx, api.UserInfo{Role: "admin"}, "lab", admin.ID, "admin"); err != nil {
		t.Fatal(err)
	}
	rctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	req := httptest.NewRequest("GET", "/api/v1/artifact-versions/static-data-v1/files?group=lab", nil).WithContext(rctx)
	req.Header.Set("Authorization", "Bearer fixture-admin")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	// The transfer behind the preview cannot run against the fake cluster, so the scoped read
	// ends unavailable instead of the group-scope not-found.
	if w.Code == http.StatusNotFound || strings.Contains(w.Body.String(), "artifact or version is unavailable") {
		t.Fatalf("browse of the group dataset as a member administrator = %d %s", w.Code, w.Body)
	}
}

func TestArtifactImportGroup(t *testing.T) {
	ctx := t.Context()
	cfg, err := config.Load("../../configs/server.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	cfg.StoragePool.SharedStorageClass = "shared"
	db := phase4Store(t)
	alice := joinGroup(t, db, "alice", "lab")
	joinGroup(t, db, "bob", "other")
	if _, err := db.CreateGroup(ctx, api.CreateGroupRequest{DisplayName: "research"}, "admin"); err != nil {
		t.Fatal(err)
	}
	if err := db.SetGroupMember(ctx, api.UserInfo{Role: "admin"}, "research", alice.ID, "member"); err != nil {
		t.Fatal(err)
	}
	client := fake.NewSimpleClientset()
	dyn := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme())
	s := server{cfg: cfg, db: db, tenants: tenant.New(client, dyn, cfg), jobs: k8s.New(client, dyn, cfg)}
	user := api.UserInfo{TenantID: alice.ID, Namespace: alice.Namespace}
	for _, group := range []string{"", "research", "other"} {
		artifact, _, err := db.CreateArtifact(ctx, alice.ID, "alice", "dataset", "data"+group, "", nil)
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest("POST", "/import", strings.NewReader(`{"version":1,"source":"workspace:data","group":"`+group+`"}`))
		r.SetPathValue("id", artifact.ID)
		w := httptest.NewRecorder()
		err = s.importArtifact(w, r, user, "")
		if group == "other" {
			if err == nil || !strings.Contains(err.Error(), "group not found") {
				t.Fatalf("nonmember import returned %v", err)
			}
			continue
		}
		if err != nil || w.Code != http.StatusAccepted {
			t.Fatalf("import group %q returned %d, %v", group, w.Code, err)
		}
		var out api.ArtifactImport
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		job, err := client.BatchV1().Jobs(alice.Namespace).Get(ctx, out.Job, meta.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		want := group
		if want == "" {
			want = "lab"
		}
		if job.Labels["kueue.x-k8s.io/queue-name"] != config.QueueName(want) || job.Labels["next-hephaestus.io/group"] != want || out.Version.Owner != "alice" {
			t.Fatalf("group %q: labels %v, owner %q", group, job.Labels, out.Version.Owner)
		}
	}
}

func TestWildcardAppGrant(t *testing.T) {
	for _, scheme := range []string{"https", "http"} {
		t.Run(scheme, func(t *testing.T) { testWildcardAppGrant(t, scheme) })
	}
}

func testWildcardAppGrant(t *testing.T, scheme string) {
	t.Helper()
	db := phase4Store(t)
	identity, err := db.UpsertIdentity(t.Context(), api.UserInfo{Issuer: "issuer", Subject: "user", Username: "alice"}, true, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	value, err := db.NewSession(t.Context(), identity.ID, nil, time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	consoleOrigin := scheme + "://console.example.com"
	cfg := &config.Config{Web: config.Web{PublicURL: consoleOrigin, ProxyWildcardDomain: "*.apps.example.com"}}
	d := &apps.Deployment{ObjectMeta: meta.ObjectMeta{Name: "studio", Namespace: identity.Namespace, Labels: map[string]string{
		"next-hephaestus.io/managed-by": "next-hephaestus", "next-hephaestus.io/kind": "devpod", "next-hephaestus.io/devpod": "studio",
	}}}
	d.Spec.Template.Spec.Containers = []core.Container{{Ports: []core.ContainerPort{{ContainerPort: 8888}}}}
	h := New(cfg, nil, nil, k8s.New(fake.NewSimpleClientset(d), nil, cfg), nil, nil, Options{Store: db})
	session := &http.Cookie{Name: auth.SessionCookie, Value: value}
	open := httptest.NewRequest("GET", consoleOrigin+"/auth/app-redirect?devpod=studio&port=8888&path=%2Flab", nil)
	open.AddCookie(session)
	// An unstarted DevPod still has a valid isolated app origin.
	w := checkRequest(t, h, open, 302, "")
	target, err := url.Parse(w.Header().Get("Location"))
	if err != nil || target.Scheme != scheme || target.Host != "8888--studio--alice.apps.example.com" {
		t.Fatal(target, err)
	}
	other := *target
	other.Host = "8889--studio--alice.apps.example.com"
	checkRequest(t, h, httptest.NewRequest("GET", other.String(), nil), 401, "invalid app session")
	w = checkRequest(t, h, httptest.NewRequest("GET", target.String(), nil), 302, "")
	cookies := w.Result().Cookies()
	if len(cookies) != 1 || cookies[0].Name != auth.AppCookie || cookies[0].Secure != (scheme == "https") ||
		!cookies[0].HttpOnly || cookies[0].MaxAge != 3600 ||
		w.Header().Get("Location") != "/lab" {
		t.Fatalf("unexpected app cookie %v or redirect %q", cookies, w.Header().Get("Location"))
	}
	appOrigin := scheme + "://" + target.Host
	post := func(origin string) *http.Request {
		r := httptest.NewRequest("POST", appOrigin+"/api/kernels", nil)
		r.Header.Set("Origin", origin)
		r.AddCookie(cookies[0])
		return r
	}
	checkRequest(t, h, post(appOrigin), 409, "NOT_READY")
	checkRequest(t, h, post(consoleOrigin), 403, "cross-origin app request denied")
	pathProxy := httptest.NewRequest("GET", consoleOrigin+"/api/v1/devpods/studio/proxy/8888/lab", nil)
	pathProxy.AddCookie(session)
	checkRequest(t, h, pathProxy, 403, "app-redirect")
}

func checkRequest(t *testing.T, h http.Handler, r *http.Request, status int, contains string) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != status || !strings.Contains(w.Body.String(), contains) {
		t.Fatalf("%s %s got %d %s, want %d with %q", r.Method, r.URL.Path, w.Code, w.Body, status, contains)
	}
	return w
}

func TestGovernanceRBACAndWebhook(t *testing.T) {
	ctx := t.Context()
	db := phase4Store(t)
	cfg, err := config.Load("../../configs/server.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Datasets, cfg.Tenant.AutoApprove = nil, false
	cfg.Auth.AdminUsernames = []string{"admin"}
	cfg.Auth.DevStaticTokens = map[string]string{"fixture-admin": "admin", "fixture-bob": "bob", "fixture-lead": "lead", "fixture-member": "alice"}
	cfg.Billing = config.Billing{Mode: "prepaid", WebhookSecrets: map[string]string{"fixture": "test-signing-key"}}
	v, err := auth.NewStaticVerifier(cfg.Auth)
	if err != nil {
		t.Fatal(err)
	}
	client := fake.NewSimpleClientset()
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		k8s.JobSets: "JobSetList", k8s.Workflows: "WorkflowList",
	})
	h := New(cfg, v, tenant.New(client, dyn, cfg), k8s.New(client, dyn, cfg), nil, nil, Options{Store: db})
	bear := func(method, path, who, body string) *http.Request {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer fixture-"+who)
		return r
	}
	checkRequest(t, h, bear("GET", "/api/v1/me", "member", ""), 200, `"status":"pending_approval"`)
	checkRequest(t, h, bear("GET", "/api/v1/jobs", "member", ""), 403, "TENANT_PENDING_APPROVAL")
	checkRequest(t, h, bear("GET", "/api/v1/admin/tenants", "member", ""), 403, "FORBIDDEN")
	w := checkRequest(t, h, bear("GET", "/api/v1/admin/tenants", "admin", ""), 200, `"directory_enabled":false`)
	var listing struct{ Tenants []api.AdminTenantInfo }
	if err := json.Unmarshal(w.Body.Bytes(), &listing); err != nil || len(listing.Tenants) != 2 {
		t.Fatal(listing, err)
	}
	id := listing.Tenants[1].ID
	url := "/api/v1/admin/tenants/" + id
	checkRequest(t, h, bear("PATCH", url, "admin", `{"status":"suspended"}`), 200, `"status":"suspended"`)
	checkRequest(t, h, bear("GET", "/api/v1/jobs", "member", ""), 403, "TENANT_SUSPENDED")
	checkRequest(t, h, bear("PATCH", url, "admin", `{"status":"active"}`), 200, `"status":"active"`)
	start := time.Date(2026, time.March, 1, 12, 0, 0, 0, time.UTC)
	// The balance, the usage and the arrears belong to the group the tenant runs under.
	const group = "lab"
	platform := api.UserInfo{Role: "admin"}
	if _, err := db.CreateGroup(ctx, api.CreateGroupRequest{DisplayName: group}, "admin"); err != nil {
		t.Fatal(err)
	}
	if err := db.SetGroupMember(ctx, platform, group, id, "member"); err != nil {
		t.Fatal(err)
	}
	if err := db.SetDefaultGroup(ctx, id, group); err != nil {
		t.Fatal(err)
	}
	// A group administrator and a platform administrator both act under the group, so the
	// ledger assertions below can cover every visibility over HTTP. They join the existing
	// group through identity upserts, which keeps the audit log free of stray creates.
	lead, err := db.UpsertIdentity(ctx, api.UserInfo{Issuer: "heph:dev-static", Subject: "lead", Username: "lead"}, true, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SetGroupMember(ctx, platform, group, lead.ID, "admin"); err != nil {
		t.Fatal(err)
	}
	adminUser, err := db.UpsertIdentity(ctx, api.UserInfo{Issuer: "heph:dev-static", Subject: "admin", Username: "admin"}, true, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SetGroupMember(ctx, platform, group, adminUser.ID, "member"); err != nil {
		t.Fatal(err)
	}
	if err := db.Meter(ctx, id, group, api.UsageBucket{WorkloadUID: "pod", BucketStart: start, StorageGiB: 1.25, CostMicros: 100}, true); err != nil {
		t.Fatal(err)
	}
	if err := db.Meter(ctx, id, group, api.UsageBucket{WorkloadUID: "other", BucketStart: start}, true); err != nil {
		t.Fatal(err)
	}
	usage := "/api/v1/billing/usage?from=" + start.Format(time.RFC3339) + "&to=" + start.Add(time.Minute).Format(time.RFC3339)
	w = checkRequest(t, h, bear("GET", usage, "member", ""), 200, `"storage_gib":1.25`)
	var usageResult struct {
		Buckets []struct {
			StorageGiB *float64 `json:"storage_gib"`
		}
	}
	if err := json.Unmarshal(w.Body.Bytes(), &usageResult); err != nil || len(usageResult.Buckets) != 2 {
		t.Fatalf("usage JSON = %s, %v", w.Body, err)
	}
	quantities := map[float64]bool{}
	for _, b := range usageResult.Buckets {
		if b.StorageGiB == nil {
			t.Fatal("usage bucket is missing storage_gib")
		}
		quantities[*b.StorageGiB] = true
	}
	if !quantities[0] || !quantities[1.25] {
		t.Fatalf("usage quantities = %v", quantities)
	}
	w = checkRequest(t, h, bear("GET", usage+"&format=csv", "member", ""), 200, "storage_gib")
	rows, err := csv.NewReader(w.Body).ReadAll()
	if err != nil || len(rows) != 3 || rows[0][len(rows[0])-1] != "storage_gib" {
		t.Fatalf("usage CSV = %v, %v", rows, err)
	}
	a, b := rows[1][len(rows[0])-1], rows[2][len(rows[0])-1]
	if !(a == "0" && b == "1.25" || a == "1.25" && b == "0") {
		t.Fatalf("CSV storage quantities = %q, %q", a, b)
	}
	checkRequest(t, h, bear("GET", usage+"&aggregate=hourly", "member", ""), 400, "aggregate must be daily")
	day := time.Date(2026, time.April, 2, 0, 0, 0, 0, time.UTC)
	for i, bucket := range []api.UsageBucket{
		{WorkloadUID: "window", BucketStart: day.Add(-2 * time.Minute), CostMicros: 99},
		{WorkloadUID: "window", BucketStart: day.Add(-time.Minute), CostMicros: 1_234_567, VGPUFraction: 1.5},
		{WorkloadUID: "window", BucketStart: day, CostMicros: 1_000_001, VGPUFraction: 0.75},
		{WorkloadUID: "window", BucketStart: day.Add(time.Minute), CostMicros: 99},
	} {
		if err := db.Meter(ctx, id, group, bucket, false); err != nil {
			t.Fatalf("meter bucket %d: %v", i, err)
		}
	}
	window := "/api/v1/billing/usage?from=2026-04-01T18:59:00-05:00&to=2026-04-01T19:01:00-05:00"
	// A second member bills into the same group and window: the daily aggregate keeps a plain
	// member to their own rows and still shows the group administrator the whole group.
	peer, err := db.UpsertIdentity(ctx, api.UserInfo{Issuer: "heph:dev-static", Subject: "peer", Username: "peer"}, true, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SetGroupMember(ctx, platform, group, peer.ID, "member"); err != nil {
		t.Fatal(err)
	}
	if err := db.Meter(ctx, peer.ID, group, api.UsageBucket{WorkloadUID: "peer", BucketStart: day.Add(-time.Minute), CostMicros: 777, VGPUFraction: 1}, false); err != nil {
		t.Fatal(err)
	}
	w = checkRequest(t, h, bear("GET", window+"&aggregate=daily&format=json", "member", ""), 200, `"daily"`)
	type usageDay struct {
		Day      string  `json:"day"`
		Cost     int64   `json:"cost_micros"`
		GPUHours float64 `json:"gpu_hours"`
	}
	var result struct{ Daily []usageDay }
	want := []usageDay{{"2026-04-01T00:00:00Z", 1_234_567, 0.025}, {"2026-04-02T00:00:00Z", 1_000_001, 0.0125}}
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil || !slices.Equal(result.Daily, want) {
		t.Fatalf("daily usage = %s, want %v, decode error = %v", w.Body, want, err)
	}
	w = checkRequest(t, h, bear("GET", window+"&aggregate=daily&format=json&group=lab", "lead", ""), 200, `"daily"`)
	var groupDaily struct{ Daily []usageDay }
	groupWant := []usageDay{{"2026-04-01T00:00:00Z", 1_234_567 + 777, 0.025 + 1.0/60}, {"2026-04-02T00:00:00Z", 1_000_001, 0.0125}}
	if err := json.Unmarshal(w.Body.Bytes(), &groupDaily); err != nil || !slices.Equal(groupDaily.Daily, groupWant) {
		t.Fatalf("group daily usage = %s, want %v, decode error = %v", w.Body, groupWant, err)
	}
	checkRequest(t, h, bear("GET", "/api/v1/billing/usage?from=2026-04-03T00:00:00Z&to=2026-04-04T00:00:00Z&aggregate=daily", "member", ""), 200, `"daily":[]`)
	w = checkRequest(t, h, bear("GET", window, "member", ""), 200, `"buckets"`)
	var raw api.BillingUsage
	if err := json.Unmarshal(w.Body.Bytes(), &raw); err != nil || len(raw.Buckets) != 2 {
		t.Fatalf("raw usage = %s, %v", w.Body, err)
	}
	w = checkRequest(t, h, bear("GET", window+"&format=csv", "member", ""), 200, "storage_gib")
	withAggregate := checkRequest(t, h, bear("GET", window+"&format=csv&aggregate=daily", "member", ""), 200, "storage_gib")
	if w.Body.String() != withAggregate.Body.String() || w.Header().Get("Content-Disposition") != `attachment; filename="usage.csv"` {
		t.Fatal("usage CSV contract changed")
	}
	rows, err = csv.NewReader(w.Body).ReadAll()
	if err != nil || len(rows) != 3 ||
		!slices.Equal(rows[0], usageColumns) ||
		!slices.Equal(rows[1], []string{raw.Buckets[0].ID, id, "window", "", "", "", "2026-04-02T00:00:00Z", "0", "0", "0.75", "1000001", "0"}) ||
		!slices.Equal(rows[2], []string{raw.Buckets[1].ID, id, "window", "", "", "", "2026-04-01T23:59:00Z", "0", "0", "1.5", "1234567", "0"}) {
		t.Fatalf("usage CSV = %v, %v", rows, err)
	}
	// A tenant outside the group learns nothing about its balance, usage or ledger. Bob has
	// authenticated but joined no group; the platform administrator is a member here and reads
	// every row.
	for _, path := range []string{"/api/v1/billing/summary?group=lab", "/api/v1/billing/ledger?group=lab", usage + "&group=lab"} {
		checkRequest(t, h, bear("GET", path, "bob", ""), 404, "group not found")
	}
	checkRequest(t, h, bear("GET", "/api/v1/billing/summary", "bob", ""), 404, "no default group")
	if _, err := db.AdvanceArrears(ctx, time.Now(), 0); err != nil {
		t.Fatal(err)
	}
	checkRequest(t, h, bear("POST", "/api/v1/jobs", "member", `{"flavor":"cpu-small","image":"pytorch-cpu","command":["true"]}`), 402, "PAYMENT_REQUIRED")
	body := `{"group_id":"` + group + `","external_id":"payment-1","amount_micros":125}`
	pay := func(body, signature string) *http.Request {
		r := httptest.NewRequest("POST", "/api/v1/billing/webhooks/fixture", strings.NewReader(body))
		r.Header.Set("X-Heph-Signature", signature)
		return r
	}
	sign := func(body string) string {
		mac := hmac.New(sha256.New, []byte(cfg.Billing.WebhookSecrets["fixture"]))
		mac.Write([]byte(body))
		return hex.EncodeToString(mac.Sum(nil))
	}
	oldBody := `{"tenant_id":"` + id + `","external_id":"payment-1","amount_micros":125}`
	checkRequest(t, h, pay(oldBody, sign(oldBody)), 400, "invalid payment order")
	checkRequest(t, h, pay(body, sign(oldBody)), 401, "signature")
	for range 2 {
		checkRequest(t, h, pay(body, sign(body)), 204, "")
	}
	checkRequest(t, h, bear("GET", "/api/v1/billing/summary", "member", ""), 200, `"group_id":"lab","display_name":"lab","mode":"prepaid","currency":"USD","billing_state":"normal","balance_micros":25`)
	w = checkRequest(t, h, bear("GET", "/api/v1/billing/ledger?limit=10", "member", ""), 200, "")
	var ledger struct {
		Total   int `json:"total"`
		Entries []struct {
			api.LedgerEntry
			Username json.RawMessage `json:"username"`
		} `json:"entries"`
	}
	// A plain member sees only their own rows: the group top-up, which names no tenant, stays
	// with the administrators.
	if err := json.Unmarshal(w.Body.Bytes(), &ledger); err != nil || ledger.Total != 1 || len(ledger.Entries) != 1 ||
		ledger.Entries[0].EntryType != "charge" || string(ledger.Entries[0].Username) != `"alice"` {
		t.Fatalf("ledger = %s, want one own charge, decode error: %v", w.Body, err)
	}
	// The full ledger, top-up included, is the administrators' view over HTTP too: each names
	// the group explicitly, since the bootstrap administrator has no default group.
	for _, who := range []string{"lead", "admin"} {
		w = checkRequest(t, h, bear("GET", "/api/v1/billing/ledger?group=lab&limit=10", who, ""), 200, "")
		if err := json.Unmarshal(w.Body.Bytes(), &ledger); err != nil || ledger.Total != 2 || len(ledger.Entries) != 2 {
			t.Fatalf("%s ledger = %s, want both entries, decode error: %v", who, w.Body, err)
		}
	}
	all, total, err := db.Ledger(ctx, group, "", 10, 0)
	if err != nil || total != 2 {
		t.Fatalf("unfiltered ledger = %d entries, %v", total, err)
	}
	buckets, err := db.Usage(ctx, group, "", start, start.Add(time.Minute))
	if err != nil || len(buckets) != 2 {
		t.Fatalf("group usage = %+v, %v", buckets, err)
	}
	// Each charge names the group that paid and the member whose workload caused it.
	var charged string
	for _, b := range buckets {
		if b.CostMicros == 100 {
			charged = b.ID
		}
	}
	entries := make(map[string]int)
	for _, entry := range all {
		entries[entry.EntryType]++
		switch entry.EntryType {
		case "charge":
			if entry.Username != "alice" || entry.GroupID != group || entry.TenantID != id || entry.AmountMicros != -100 ||
				entry.BalanceAfterMicros != -100 || entry.ReferenceID != charged || entry.Note != "" || entry.CreatedBy != "system" {
				t.Fatalf("unexpected charge: %+v", entry)
			}
		case "topup":
			if entry.GroupID != group || entry.TenantID != "" || entry.Username != "" || entry.AmountMicros != 125 ||
				entry.BalanceAfterMicros != 25 || entry.ReferenceID == "" {
				t.Fatalf("unexpected topup: %+v", entry)
			}
		}
	}
	if entries["charge"] != 1 || entries["topup"] != 1 {
		t.Fatalf("ledger entry counts = %v, want one charge and one topup", entries)
	}
	w = checkRequest(t, h, bear("GET", "/api/v1/admin/billing/summary", "admin", ""), 200, `"flavor_rates":[]`)
	// The summary lists the one group this test creates; find lab by its ID instead of matching
	// the whole JSON.
	var summary struct {
		Groups []api.GroupBilling `json:"groups"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &summary); err != nil || len(summary.Groups) != 1 {
		t.Fatalf("admin billing summary = %s, %v", w.Body, err)
	}
	var lab *api.GroupBilling
	for i := range summary.Groups {
		if summary.Groups[i].ID == group {
			lab = &summary.Groups[i]
		}
	}
	if lab == nil || lab.BalanceMicros != 25 || lab.TopupMicros != 125 || lab.TotalSpendMicros != 2234866+777 {
		t.Fatalf("lab billing entry = %+v", lab)
	}
	checkRequest(t, h, bear("GET", "/api/v1/admin/billing/summary?format=csv", "admin", ""), 200, "group_id,billing_state,balance_micros,topup_micros,month_spend_micros,total_spend_micros,gpu_hours")

	// Administrators credit a group, and the entry records which administrator did it.
	const credits = "/api/v1/admin/billing/credits"
	checkRequest(t, h, bear("POST", credits, "member", `{"group_id":"lab","entry_type":"grant","amount_micros":5}`), 403, "FORBIDDEN")
	checkRequest(t, h, bear("POST", credits, "admin", `{"group_id":"ghost","entry_type":"grant","amount_micros":5}`), 404, "group not found")
	checkRequest(t, h, bear("POST", credits, "admin", `{"group_id":"lab","entry_type":"grant","amount_micros":5,"note":"bonus"}`), 201,
		`"group_id":"lab","tenant_id":"`+listing.Tenants[0].ID+`","entry_type":"grant","amount_micros":5,"balance_after_micros":30,"reference_id":"","note":"bonus","created_by":"admin"`)
	// The audit log holds one membership write per joined tenant of lab: alice, lead, admin and peer.
	w = checkRequest(t, h, bear("GET", "/api/v1/admin/audit", "admin", ""), 200, `"action":"group.member.set"`)
	var audit struct {
		Total   int `json:"total"`
		Entries []api.AuditEntry
	}
	if err := json.Unmarshal(w.Body.Bytes(), &audit); err != nil {
		t.Fatal(err)
	}
	memberSets := 0
	for _, entry := range audit.Entries {
		if entry.Action == "group.member.set" && entry.Target == group {
			memberSets++
		}
	}
	if memberSets != 4 {
		t.Fatalf("lab membership writes in the audit log = %d, want 4", memberSets)
	}
}

func TestBrowserOAuthAndCSRF(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	var issuer, challenge, nonce string
	var exchange sync.Mutex
	const origin = "https://console.example.com"
	oidc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			_ = json.NewEncoder(w).Encode(map[string]any{"issuer": issuer, "authorization_endpoint": issuer + "/authorize",
				"token_endpoint": issuer + "/token", "jwks_uri": issuer + "/keys", "id_token_signing_alg_values_supported": []string{"RS256"}})
		case "/keys":
			_ = json.NewEncoder(w).Encode(map[string]any{"keys": []any{map[string]any{"kty": "RSA", "kid": "fixture", "n": base64.RawURLEncoding.EncodeToString(key.N.Bytes()), "e": "AQAB"}}})
		case "/token":
			exchange.Lock()
			defer exchange.Unlock()
			if err := r.ParseForm(); err != nil {
				t.Error(err)
				w.WriteHeader(400)
				return
			}
			verifier := sha256.Sum256([]byte(r.Form.Get("code_verifier")))
			if challenge != base64.RawURLEncoding.EncodeToString(verifier[:]) || r.Form.Get("redirect_uri") != origin+"/auth/callback" {
				t.Error("unexpected OAuth redirect or verifier")
				w.WriteHeader(400)
				return
			}
			claims, _ := json.Marshal(map[string]any{"iss": issuer, "sub": "person-1", "aud": "browser", "nonce": nonce,
				"exp": time.Now().Add(time.Minute).Unix(), "preferred_username": "alice", "email": "alice@example.com"})
			raw := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","kid":"fixture"}`)) + "." + base64.RawURLEncoding.EncodeToString(claims)
			hash := sha256.Sum256([]byte(raw))
			signature, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, hash[:])
			if err != nil {
				t.Error(err)
				w.WriteHeader(500)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "fixture-access", "token_type": "Bearer", "id_token": raw + "." + base64.RawURLEncoding.EncodeToString(signature)})
		default:
			http.NotFound(w, r)
		}
	}))
	defer oidc.Close()
	issuer = oidc.URL
	cfg := &config.Config{Auth: config.Auth{IssuerURL: issuer, ClientID: "browser", Audience: "cli", UsernameClaim: "preferred_username", GroupsClaim: "groups"},
		Web: config.Web{PublicURL: origin}}
	v, err := auth.NewVerifier(context.Background(), cfg.Auth)
	if err != nil {
		t.Fatal(err)
	}
	h := New(cfg, v, nil, nil, nil, nil, Options{Store: phase4Store(t)})
	checkRequest(t, h, httptest.NewRequest("GET", "/auth/login?next=%2F%2Foutside.example.com", nil), 400, "relative path")
	next := "/workloads/jobs/training?from=bookmark"
	w := checkRequest(t, h, httptest.NewRequest("GET", "/auth/login?next="+url.QueryEscape(next), nil), 302, "")
	authURL, err := url.Parse(w.Header().Get("Location"))
	if err != nil || authURL.Path != "/authorize" {
		t.Fatal(authURL, err)
	}
	query := authURL.Query()
	exchange.Lock()
	challenge, nonce = query.Get("code_challenge"), query.Get("nonce")
	exchange.Unlock()
	cookies := w.Result().Cookies()
	if challenge == "" || nonce == "" || query.Get("code_challenge_method") != "S256" || len(cookies) != 1 || !cookies[0].HttpOnly {
		t.Fatal("missing PKCE, nonce or login cookie")
	}
	callback := func(state string) *http.Request {
		r := httptest.NewRequest("GET", "/auth/callback?code=fixture&state="+url.QueryEscape(state), nil)
		r.AddCookie(cookies[0])
		return r
	}
	checkRequest(t, h, callback("invalid"), 401, "invalid OAuth")
	w = checkRequest(t, h, callback(query.Get("state")), 302, "")
	var session *http.Cookie
	for _, c := range w.Result().Cookies() {
		if c.Name == auth.SessionCookie {
			session = c
		}
	}
	if session == nil || !session.HttpOnly || !session.Secure || session.SameSite != http.SameSiteLaxMode || w.Header().Get("Location") != next {
		t.Fatal("missing session attributes or redirect")
	}
	browser := func(method, path, from string) *http.Request {
		r := httptest.NewRequest(method, path, nil)
		r.AddCookie(session)
		if from != "" {
			r.Header.Set("Origin", from)
		}
		return r
	}
	checkRequest(t, h, browser("GET", "/api/v1/me", ""), 200, `"email":"alice@example.com"`)
	checkRequest(t, h, browser("POST", "/auth/logout", "https://outside.example.com"), 403, "cross-origin")
	checkRequest(t, h, browser("POST", "/auth/logout", ""), 403, "cross-origin")
	checkRequest(t, h, browser("POST", "/auth/logout", origin), 204, "")
	checkRequest(t, h, browser("GET", "/api/v1/me", ""), 401, "UNAUTHENTICATED")
}
