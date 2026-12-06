package server

import (
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/auth"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/k8s"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/storage"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/store"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/tenant"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
	ktesting "k8s.io/client-go/testing"
)

func TestGroupAuthorizationAndMembership(t *testing.T) {
	db := phase4Store(t)
	cfg := &config.Config{Auth: config.Auth{AdminUsernames: []string{"admin"}, DevStaticTokens: map[string]string{
		"fixture-admin": "admin", "fixture-lead": "lead", "fixture-alice": "alice", "fixture-bob": "bob", "fixture-carol": "carol",
	}}}
	cfg.Tenant.AutoApprove = true
	cfg.Datasets = []config.Dataset{{DatasetInfo: api.DatasetInfo{Name: "open", MountPath: "/data/open"},
		PVCName: "dataset-open", StorageClass: "shared-readonly", AllowedGroups: []string{"*"}}}
	v, err := auth.NewStaticVerifier(cfg.Auth)
	if err != nil {
		t.Fatal(err)
	}
	// Group routes never reconcile cluster resources. They read the cluster only to check a
	// queue binding against its ClusterQueues.
	cfg.Tenant.KueueAPIVersion = "kueue.x-k8s.io/v1beta1"
	clusterQueues := tenant.KueueResource(cfg.Tenant.KueueAPIVersion, "clusterqueues")
	localQueues := tenant.KueueResource(cfg.Tenant.KueueAPIVersion, "localqueues")
	workloads := tenant.KueueResource(cfg.Tenant.KueueAPIVersion, "workloads")
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		clusterQueues: "ClusterQueueList", k8s.JobSets: "JobSetList", k8s.Workflows: "WorkflowList",
		tenant.KueueResource(cfg.Tenant.KueueAPIVersion, "localqueues"): "LocalQueueList",
		tenant.KueueResource(cfg.Tenant.KueueAPIVersion, "workloads"):   "WorkloadList",
	}, &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": cfg.Tenant.KueueAPIVersion, "kind": "ClusterQueue",
		"metadata": map[string]any{"name": "research-cq"}, "spec": map[string]any{"cohortName": "research-pool"},
	}})
	kube := fake.NewSimpleClientset()
	h := New(cfg, v, nil, k8s.New(kube, dyn, cfg), nil, nil, Options{Store: db})
	call := func(who, method, path, body string, status int, contains string) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		if who != "" {
			r.Header.Set("Authorization", "Bearer fixture-"+who)
		}
		return checkRequest(t, h, r, status, contains)
	}
	tenant := func(who string) string {
		t.Helper()
		var me api.UserInfo
		if err := json.Unmarshal(call(who, http.MethodGet, "/api/v1/me", "", http.StatusOK, "").Body.Bytes(), &me); err != nil || me.ID == "" {
			t.Fatalf("tenant ID of %s: %v", who, err)
		}
		return me.ID
	}
	_, lead, alice, bob, carol := tenant("admin"), tenant("lead"), tenant("alice"), tenant("bob"), tenant("carol")
	const groups, all, forbidden, missing, noContent = "/api/v1/groups", "/api/v1/admin/groups",
		http.StatusForbidden, http.StatusNotFound, http.StatusNoContent
	member := func(group string) string { return groups + "/" + group + "/members/" }
	set := func(role string) string { return `{"role":"` + role + `"}` }

	withoutStore := httptest.NewRequest(http.MethodGet, groups, nil)
	withoutStore.Header.Set("Authorization", "Bearer fixture-bob")
	checkRequest(t, New(cfg, v, nil, nil, nil, nil), withoutStore, http.StatusServiceUnavailable, "UNAVAILABLE")
	call("", http.MethodGet, groups, "", http.StatusUnauthorized, "UNAUTHENTICATED")
	call("bob", http.MethodGet, groups, "", http.StatusOK, "[]")

	// Only platform admins create groups and list every group. A group is created under a
	// display name: the server derives its ID, and no request picks one.
	call("lead", http.MethodPost, all, `{"display_name":"lab"}`, forbidden, "administrator role required")
	call("lead", http.MethodGet, all, "", forbidden, "administrator role required")
	call("admin", http.MethodPost, all, `{"display_name":" "}`, http.StatusBadRequest, "INVALID_ARGUMENT")
	call("admin", http.MethodPost, all, `{"id":"lab"}`, http.StatusBadRequest, "INVALID_ARGUMENT")
	// A NUL is refused like any other invalid input, in either field: PostgreSQL cannot
	// store it in text.
	call("admin", http.MethodPost, all, `{"display_name":"La\u0000b"}`, http.StatusBadRequest, "INVALID_ARGUMENT")
	call("admin", http.MethodPost, all, `{"display_name":"lab","description":"Le\u0000ged"}`, http.StatusBadRequest, "INVALID_ARGUMENT")
	const (
		unboundGroup = `"status":"active","cluster_queue":"","cohort":"","allowed_datasets":[],"datasets_overridden":false,"billing_state":"normal","balance_micros":0,`
		boundGroup   = `"status":"active","cluster_queue":"research-cq","cohort":"research-pool","allowed_datasets":[],"datasets_overridden":true,"billing_state":"normal","balance_micros":0,`
	)
	call("admin", http.MethodPost, all, `{"display_name":"lab"}`, http.StatusCreated, `{"id":"lab","display_name":"lab","description":"",`+unboundGroup+`"members":[]}`)
	call("admin", http.MethodPost, all, `{"display_name":"research"}`, http.StatusCreated, `{"id":"research","display_name":"research",`)
	call("bob", http.MethodDelete, all+"/research", "", forbidden, "administrator role required")
	call("admin", http.MethodDelete, all+"/missing", "", missing, "NOT_FOUND")
	call("admin", http.MethodPost, all, `{"display_name":"disposable"}`, http.StatusCreated, "")
	idle := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": cfg.Tenant.KueueAPIVersion, "kind": "LocalQueue",
		"metadata": map[string]any{"name": "lq-disposable", "namespace": "fixture"},
		"status":   map[string]any{"pendingWorkloads": int64(0), "reservingWorkloads": int64(0), "admittedWorkloads": int64(0)},
	}}
	queues := dyn.Resource(localQueues).Namespace("fixture")
	if _, err := queues.Create(t.Context(), idle, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"pendingWorkloads", "reservingWorkloads", "admittedWorkloads"} {
		active := idle.DeepCopy()
		if err := unstructured.SetNestedField(active.Object, int64(1), "status", field); err != nil {
			t.Fatal(err)
		}
		if _, err := queues.Update(t.Context(), active, metav1.UpdateOptions{}); err != nil {
			t.Fatal(err)
		}
		call("admin", http.MethodDelete, all+"/disposable", "", http.StatusConflict, field)
	}
	if _, err := queues.Update(t.Context(), idle, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	legacyLabels := map[string]string{"kueue.x-k8s.io/queue-name": idle.GetName()}
	deployments := kube.AppsV1().Deployments("fixture")
	if _, err := deployments.Create(t.Context(), &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "legacy", Labels: legacyLabels},
	}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	call("admin", http.MethodDelete, all+"/disposable", "", http.StatusConflict, "DevPod references")
	if err := deployments.Delete(t.Context(), "legacy", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	for kind, gvr := range map[string]schema.GroupVersionResource{
		"JobSet":   k8s.JobSets,
		"Workflow": k8s.Workflows,
		"Workload": workloads,
	} {
		obj := &unstructured.Unstructured{}
		obj.SetGroupVersionKind(gvr.GroupVersion().WithKind(kind))
		obj.SetName("legacy")
		obj.SetNamespace("fixture")
		if kind == "Workload" {
			if err := unstructured.SetNestedField(obj.Object, idle.GetName(), "spec", "queueName"); err != nil {
				t.Fatal(err)
			}
		} else {
			obj.SetLabels(legacyLabels)
		}
		resource := dyn.Resource(gvr).Namespace("fixture")
		if _, err := resource.Create(t.Context(), obj, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
		call("admin", http.MethodDelete, all+"/disposable", "", http.StatusConflict, kind+" references")
		if err := resource.Delete(t.Context(), obj.GetName(), metav1.DeleteOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	listErr := apierrors.NewForbidden(k8s.Workflows.GroupResource(), "", os.ErrPermission)
	for _, resource := range []schema.GroupVersionResource{k8s.JobSets, k8s.Workflows} {
		dyn.PrependReactor("list", resource.Resource, func(ktesting.Action) (bool, runtime.Object, error) {
			if listErr != nil {
				return true, nil, listErr
			}
			return true, nil, apierrors.NewGenericServerResponse(http.StatusNotFound, "list", resource.GroupResource(), "", "", 0, false)
		})
	}
	call("admin", http.MethodDelete, all+"/disposable", "", http.StatusServiceUnavailable, "cannot check group")
	listErr = nil
	call("admin", http.MethodDelete, all+"/disposable", "", noContent, "")
	if _, err := queues.Get(t.Context(), idle.GetName(), metav1.GetOptions{}); err != nil {
		t.Fatal(err)
	}
	call("admin", http.MethodDelete, all+"/disposable", "", missing, "NOT_FOUND")
	_, err = kube.BatchV1().Jobs("fixture").Create(t.Context(), &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{Name: "active", Labels: map[string]string{"kueue.x-k8s.io/queue-name": "lq-research"}},
	}, metav1.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	call("admin", http.MethodDelete, all+"/research", "", http.StatusConflict, "Job references")
	call("admin", http.MethodGet, all, "", http.StatusOK, `"id":"research"`)

	// Only platform admins bind a queue or set the dataset allowlist, so only they list every dataset.
	call("lead", http.MethodGet, "/api/v1/admin/datasets", "", forbidden, "administrator role required")
	call("admin", http.MethodGet, "/api/v1/admin/datasets", "", http.StatusOK, `[{"name":"open","mount_path":"/data/open"}]`)
	call("lead", http.MethodPatch, all+"/lab", `{"cluster_queue":"research-cq"}`, forbidden, "administrator role required")
	call("admin", http.MethodPatch, all+"/ghost", `{"cluster_queue":"research-cq"}`, missing, "NOT_FOUND")
	call("admin", http.MethodPatch, all+"/lab", `{"cohort":"Bad Name"}`, http.StatusBadRequest, "invalid queue or cohort name")
	call("admin", http.MethodPatch, all+"/lab", `{"allowed_datasets":["unknown"]}`, http.StatusBadRequest, "unknown dataset")
	call("admin", http.MethodPatch, all+"/lab", `{"display_name":" "}`, http.StatusBadRequest, "INVALID_ARGUMENT")
	call("admin", http.MethodPatch, all+"/lab", `{"display_name":"La\u0000b"}`, http.StatusBadRequest, "INVALID_ARGUMENT")
	call("admin", http.MethodPatch, all+"/lab", `{"description":"Le\u0000ged"}`, http.StatusBadRequest, "INVALID_ARGUMENT")
	call("admin", http.MethodPatch, all+"/lab", `{"cluster_queue":"research-cq","cohort":"research-pool","allowed_datasets":[]}`, noContent, "")
	for _, m := range [][3]string{{"lab", lead, "admin"}, {"lab", alice, "member"}, {"research", lead, "member"}} {
		call("admin", http.MethodPut, member(m[0])+m[1], set(m[2]), noContent, "")
	}
	call("lead", http.MethodDelete, all+"/lab", "", forbidden, "administrator role required")
	call("admin", http.MethodDelete, all+"/lab", "", http.StatusConflict, "still has members")
	call("admin", http.MethodPut, member("lab")+bob, set("owner"), http.StatusBadRequest, "role must be admin or member")
	call("admin", http.MethodPut, member("lab")+"ghost", set("member"), missing, "NOT_FOUND")
	call("admin", http.MethodPut, member("ghost")+bob, set("member"), missing, "NOT_FOUND")
	const memberships = `[{"id":"lab","display_name":"lab","role":"admin","default":false,"status":"active"},{"id":"research","display_name":"research","role":"member","default":false,"status":"active"}]`
	call("lead", http.MethodGet, groups, "", http.StatusOK, memberships)
	call("alice", http.MethodGet, groups, "", http.StatusOK, `[{"id":"lab","display_name":"lab","role":"member","default":false,"status":"active"}]`)

	owner, err := db.Tenant(t.Context(), lead)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.RecordJob(t.Context(), api.JobRecord{UID: "history-uid", TenantID: lead, Namespace: owner.Namespace, Group: "lab", Kind: api.KindJob, Name: "training", Terminal: true}); err != nil {
		t.Fatal(err)
	}
	const history = "/api/v1/job-history/history-uid?group="
	call("lead", http.MethodGet, history+"lab", "", http.StatusOK, "history-uid")
	call("alice", http.MethodGet, history+"lab", "", missing, "job not found")
	call("lead", http.MethodGet, history+"research", "", missing, "job not found")
	call("alice", http.MethodGet, history+"research", "", missing, "group not found")
	// Two TensorBoard Event records with masked CRC32C, for loss at steps 7 and 8.
	events, err := hex.DecodeString("11000000000000009d6db52e10072a0d0a0b0a046c6f7373150000003f704ded7c" +
		"11000000000000009d6db52e10082a0d0a0b0a046c6f7373150000000023f2c099")
	if err != nil {
		t.Fatal(err)
	}
	pods := kube.CoreV1().Pods(owner.Namespace)
	if _, err := pods.Create(t.Context(), &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "training"}}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	mount := t.TempDir()
	if err := os.Mkdir(filepath.Join(mount, "run"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mount, "run", "events.out.tfevents.fixture"), events, 0600); err != nil {
		t.Fatal(err)
	}
	batch, err := storage.ScanJobMetrics(t.Context(), mount, "run", nil, 16)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.SaveJobMetrics(t.Context(), "history-uid", 0, batch, store.MetricComplete); err != nil {
		t.Fatal(err)
	}
	const metrics = "/api/v1/job-history/history-uid/metrics?group="
	before := call("lead", http.MethodGet, metrics+"lab", "", http.StatusOK, `"tag":"loss","step":7,"wall_time":0,"value":0.5`).Body.String()
	if err := pods.Delete(t.Context(), "training", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	after := call("lead", http.MethodGet, metrics+"lab", "", http.StatusOK, "").Body.String()
	if before != after {
		t.Fatalf("metrics changed after Pod deletion: %s != %s", before, after)
	}
	var metricsPage struct {
		Points []storage.TFScalar `json:"points"`
		Next   string             `json:"next"`
	}
	first := call("lead", http.MethodGet, metrics+"lab&limit=1", "", http.StatusOK, `"step":7`)
	if err := json.Unmarshal(first.Body.Bytes(), &metricsPage); err != nil || len(metricsPage.Points) != 1 || metricsPage.Next == "" {
		t.Fatalf("first metrics page: %s", first.Body)
	}
	call("lead", http.MethodGet, metrics+"lab&limit=1&after="+metricsPage.Next, "", http.StatusOK, `"points":[{"tag":"loss","step":8,"wall_time":0,"value":0}]`)
	call("alice", http.MethodGet, metrics+"lab&after="+metricsPage.Next, "", missing, "job not found")
	call("lead", http.MethodGet, metrics+"lab&limit=501", "", http.StatusBadRequest, "INVALID_ARGUMENT")
	call("alice", http.MethodGet, metrics+"lab", "", missing, "job not found")
	call("lead", http.MethodGet, metrics+"research", "", missing, "job not found")

	// Platform admins and the group's own admins inspect membership. Other callers
	// learn nothing about groups they do not belong to.
	lab := `"members":[{"tenant_id":"` + alice + `","username":"alice","role":"member"},` +
		`{"tenant_id":"` + lead + `","username":"lead","role":"admin"}]`
	research := `{"id":"research","display_name":"research","description":"",` + unboundGroup + `"members":[{"tenant_id":"` + lead + `","username":"lead","role":"member"}]}`
	const labGroup = `{"id":"lab","display_name":"lab","description":"",`
	call("lead", http.MethodGet, groups+"/lab", "", http.StatusOK, lab)
	call("admin", http.MethodGet, groups+"/lab", "", http.StatusOK, lab)
	call("alice", http.MethodGet, groups+"/lab", "", forbidden, "group administrator role required")
	call("lead", http.MethodGet, groups+"/research", "", forbidden, "group administrator role required")
	call("bob", http.MethodGet, groups+"/lab", "", missing, "NOT_FOUND")
	call("lead", http.MethodGet, groups+"/ghost", "", missing, "NOT_FOUND")
	call("admin", http.MethodGet, all, "", http.StatusOK, `[`+labGroup+boundGroup+lab+`},`+research+`]`)
	// A group administrator sees the balance and the bindings of the group it administers.
	call("lead", http.MethodGet, groups+"/lab", "", http.StatusOK, labGroup+boundGroup+lab+`}`)

	// Group admins exercise their role only inside their own group.
	call("lead", http.MethodPut, member("lab")+bob, set("member"), noContent, "")
	call("alice", http.MethodPut, member("lab")+carol, set("member"), forbidden, "group administrator role required")
	call("bob", http.MethodDelete, member("lab")+alice, "", forbidden, "group administrator role required")
	call("lead", http.MethodPut, member("lab")+bob, set("admin"), noContent, "")
	call("lead", http.MethodGet, groups+"/lab", "", http.StatusOK, `"username":"bob","role":"admin"`)
	call("bob", http.MethodPut, member("lab")+carol, set("member"), noContent, "")
	// Membership without the admin role is 403. No membership at all is 404.
	call("lead", http.MethodPut, member("research")+carol, set("member"), forbidden, "group administrator role required")
	call("bob", http.MethodPut, member("research")+carol, set("member"), missing, "NOT_FOUND")
	call("bob", http.MethodPut, member("ghost")+carol, set("member"), missing, "NOT_FOUND")

	// Browser sessions get the same access. Mutations stay behind the same-origin check.
	session, err := db.NewSession(t.Context(), lead, nil, time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	browser := func(method, path, origin string, status int, contains string) {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(set("member")))
		r.AddCookie(&http.Cookie{Name: auth.SessionCookie, Value: session})
		r.Header.Set("Origin", origin)
		checkRequest(t, h, r, status, contains)
	}
	browser(http.MethodGet, groups, "", http.StatusOK, memberships)
	browser(http.MethodPut, member("lab")+alice, "https://outside.example.com", forbidden, "cross-origin")
	browser(http.MethodPut, member("lab")+alice, "http://example.com", noContent, "")

	// Any member selects a default group. Removing the membership clears it.
	call("bob", http.MethodPut, groups+"/lab/default", "", noContent, "")
	call("bob", http.MethodGet, groups, "", http.StatusOK, `"default":true`)
	call("bob", http.MethodPut, groups+"/research/default", "", missing, "NOT_FOUND")
	call("admin", http.MethodPut, groups+"/lab/default", "", missing, "NOT_FOUND")
	call("lead", http.MethodDelete, member("lab")+bob, "", noContent, "")
	call("bob", http.MethodGet, groups, "", http.StatusOK, "[]")
	call("lead", http.MethodDelete, member("lab")+bob, "", missing, "NOT_FOUND")

	// Pending tenants keep reading their groups, but cannot exercise a group admin role.
	call("admin", http.MethodPut, member("lab")+carol, set("admin"), noContent, "")
	call("lead", http.MethodGet, groups+"/lab", "", http.StatusOK, `"username":"carol","role":"admin"`)
	call("admin", http.MethodPatch, "/api/v1/admin/tenants/"+carol, `{"status":"pending_approval"}`, http.StatusOK, `"status":"pending_approval"`)
	call("carol", http.MethodGet, groups, "", http.StatusOK, `[{"id":"lab","display_name":"lab","role":"admin","default":false,"status":"active"}]`)
	call("carol", http.MethodPut, groups+"/lab/default", "", noContent, "")
	call("carol", http.MethodGet, groups, "", http.StatusOK, `"default":true`)
	call("carol", http.MethodGet, groups+"/lab", "", forbidden, "TENANT_PENDING_APPROVAL")
	call("carol", http.MethodPut, member("lab")+bob, set("member"), forbidden, "TENANT_PENDING_APPROVAL")
	call("carol", http.MethodDelete, member("lab")+lead, "", forbidden, "TENANT_PENDING_APPROVAL")
	call("admin", http.MethodPatch, "/api/v1/admin/tenants/"+carol, `{"status":"active"}`, http.StatusOK, `"status":"active"`)
	call("carol", http.MethodPut, member("lab")+bob, set("member"), noContent, "")

	// A rename changes what a group is shown by. The ID it is addressed by stays.
	call("admin", http.MethodPatch, all+"/research", `{"display_name":"Research Lab","description":"Long-term projects"}`, noContent, "")
	call("lead", http.MethodGet, groups, "", http.StatusOK, `[{"id":"lab","display_name":"lab","role":"admin","default":false,"status":"active"},`+
		`{"id":"research","display_name":"Research Lab","role":"member","default":false,"status":"active"}]`)

	// Every mutation is attributed to the actor who performed it.
	type entry struct{ Actor, Action, Target, Detail string }
	var page struct {
		Entries []api.AuditEntry
		Total   int
	}
	if err := json.Unmarshal(call("admin", http.MethodGet, "/api/v1/admin/audit?q=group.", "", http.StatusOK, "").Body.Bytes(), &page); err != nil {
		t.Fatal(err)
	}
	audit := map[entry]bool{}
	for _, e := range page.Entries {
		audit[entry{e.Actor, e.Action, e.Target, e.Detail}] = true
	}
	expected := map[entry]bool{
		{"admin", "group.create", "disposable", `{"display_name":"disposable","description":""}`}:                          true,
		{"admin", "group.delete", "disposable", "{}"}:                                                                      true,
		{"admin", "group.create", "lab", `{"display_name":"lab","description":""}`}:                                        true,
		{"admin", "group.create", "research", `{"display_name":"research","description":""}`}:                              true,
		{"admin", "group.member.set", "lab", `{"tenant_id":"` + lead + `","role":"admin"}`}:                                true,
		{"admin", "group.member.set", "lab", `{"tenant_id":"` + alice + `","role":"member"}`}:                              true,
		{"admin", "group.member.set", "research", `{"tenant_id":"` + lead + `","role":"member"}`}:                          true,
		{"admin", "group.member.set", "lab", `{"tenant_id":"` + carol + `","role":"admin"}`}:                               true,
		{"lead", "group.member.set", "lab", `{"tenant_id":"` + bob + `","role":"member"}`}:                                 true,
		{"lead", "group.member.set", "lab", `{"tenant_id":"` + bob + `","role":"admin"}`}:                                  true,
		{"lead", "group.member.set", "lab", `{"tenant_id":"` + alice + `","role":"member"}`}:                               true,
		{"bob", "group.member.set", "lab", `{"tenant_id":"` + carol + `","role":"member"}`}:                                true,
		{"admin", "group.update", "lab", `{"cluster_queue":"research-cq","cohort":"research-pool","allowed_datasets":[]}`}: true,
		{"lead", "group.member.remove", "lab", `{"tenant_id":"` + bob + `"}`}:                                              true,
		{"carol", "group.member.set", "lab", `{"tenant_id":"` + bob + `","role":"member"}`}:                                true,
		{"admin", "group.update", "research", `{"display_name":"Research Lab","description":"Long-term projects"}`}:        true,
	}
	if page.Total != len(expected) || !reflect.DeepEqual(audit, expected) {
		t.Fatalf("audit = %v, total = %d", audit, page.Total)
	}
}
