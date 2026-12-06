package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/auth"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/k8s"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/tenant"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
)

// groupJob is a request for a job under a group. An empty group selects the caller's default.
func groupJob(cfg *config.Config, name, group, datasets string) string {
	return `{"name":"` + name + `","group":"` + group + `","datasets":[` + datasets + `],"flavor":"cpu-small","image":"pytorch-cpu","command":["true"],` +
		`"git":{"repo_url":"` + cfg.Auth.IssuerURL + `/alice/demo.git","commit_sha":"` + strings.Repeat("a", 40) + `"}}`
}

func TestSubmissionRoutesThroughTheSelectedGroup(t *testing.T) {
	cfg, err := config.Load("../../configs/server.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Datasets = []config.Dataset{
		{DatasetInfo: api.DatasetInfo{Name: "open", MountPath: "/data/open"}, PVCName: "dataset-open", StorageClass: "shared-readonly", AllowedGroups: []string{"*"}},
		{DatasetInfo: api.DatasetInfo{Name: "lab-only", MountPath: "/data/lab-only"}, PVCName: "dataset-lab-only", StorageClass: "shared-readonly", AllowedGroups: []string{"lab"}},
	}
	cfg.Auth.AdminUsernames = []string{"admin"}
	cfg.Auth.DevStaticTokens = map[string]string{"alice-token": "alice", "bob-token": "bob", "admin-token": "admin"}
	v, err := auth.NewStaticVerifier(cfg.Auth)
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
	// Bob signed up but belongs to no group at all.
	if _, err := db.UpsertIdentity(ctx, api.UserInfo{Issuer: "heph:dev-static", Subject: "bob", Username: "bob"}, true, false, nil); err != nil {
		t.Fatal(err)
	}
	bound := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": cfg.Tenant.KueueAPIVersion, "kind": "ClusterQueue",
		"metadata": map[string]any{"name": "research-cq"}, "spec": map[string]any{"cohortName": "research-pool"},
	}}
	client := fake.NewSimpleClientset()
	clusterQueues := tenant.KueueResource(cfg.Tenant.KueueAPIVersion, "clusterqueues")
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		k8s.JobSets: "JobSetList", k8s.Workflows: "WorkflowList", clusterQueues: "ClusterQueueList",
	}, bound)
	h := New(cfg, v, tenant.New(client, dyn, cfg), k8s.New(client, dyn, cfg), nil, nil, Options{Store: db})
	bear := func(method, path, who, body string) *http.Request {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+who+"-token")
		return r
	}
	queueOf := func(name string) string {
		t.Helper()
		set, err := dyn.Resource(k8s.JobSets).Namespace(alice.Namespace).Get(ctx, name, meta.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		return set.GetLabels()["kueue.x-k8s.io/queue-name"] + " " + set.GetLabels()["next-hephaestus.io/group"]
	}
	// An omitted group is the default group, and a named one must be one of the caller's.
	checkRequest(t, h, bear("POST", "/api/v1/jobs", "alice", groupJob(cfg, "default", "", "")), 201, "")
	checkRequest(t, h, bear("POST", "/api/v1/jobs", "alice", groupJob(cfg, "picked", "research", "")), 201, "")
	if got := queueOf("default") + " / " + queueOf("picked"); got != "lq-lab lab / lq-research research" {
		t.Fatalf("queued through %q", got)
	}
	checkRequest(t, h, bear("POST", "/api/v1/jobs", "alice", groupJob(cfg, "ghost", "ghost", "")), 404, "group not found")
	checkRequest(t, h, bear("POST", "/api/v1/devpods", "alice", `{"name":"studio","group":"research","flavor":"cpu-small","image":"pytorch-cpu"}`), 201, "")
	if d, err := client.AppsV1().Deployments(alice.Namespace).Get(ctx, "studio", meta.GetOptions{}); err != nil ||
		d.Labels["kueue.x-k8s.io/queue-name"] != "lq-research" || d.Spec.Template.Labels["next-hephaestus.io/group"] != "research" {
		t.Fatalf("DevPod labels = %v, %v", d.GetLabels(), err)
	}
	// Without a group there is nothing to queue or bill against.
	checkRequest(t, h, bear("POST", "/api/v1/jobs", "bob", groupJob(cfg, "bobs", "", "")), 404, "no default group")
	checkRequest(t, h, bear("GET", "/api/v1/quota", "bob", ""), 404, "no default group")
	for _, path := range []string{"/api/v1/quota?group=lab", "/api/v1/datasets?group=lab", "/api/v1/billing/ledger?group=lab"} {
		checkRequest(t, h, bear("GET", path, "bob", ""), 404, "group not found")
	}

	// Datasets follow the group a request acts under, including the default group.
	checkRequest(t, h, bear("GET", "/api/v1/datasets", "alice", ""), 200, `[{"name":"open","mount_path":"/data/open"},{"name":"lab-only","mount_path":"/data/lab-only"}]`)
	// Only platform admins bind a queue, a cohort and a dataset allowlist. The server lists the
	// ClusterQueues to pick from and refuses a binding that does not match one of them.
	checkRequest(t, h, bear("GET", "/api/v1/admin/options", "alice", ""), 403, "administrator role required")
	w := checkRequest(t, h, bear("GET", "/api/v1/admin/options", "admin", ""), 200, "")
	if want := `{"cluster_queues":[{"name":"research-cq","cohort":"research-pool"}],"default_cluster_queue":"default-cq",` +
		`"isolation_profiles":["shared-vgpu","exclusive-gpu","mig"]}` + "\n"; w.Body.String() != want {
		t.Fatalf("options = %s, want %s", w.Body, want)
	}
	checkRequest(t, h, bear("PATCH", "/api/v1/admin/groups/research", "alice", `{"cluster_queue":"research-cq"}`), 403, "administrator role required")
	checkRequest(t, h, bear("PATCH", "/api/v1/admin/groups/research", "admin", `{"cluster_queue":"missing-cq"}`), 400, `ClusterQueue \"missing-cq\" is not in the cluster`)
	// A cohort is checked against the queue the patch leaves the group on, here the default.
	checkRequest(t, h, bear("PATCH", "/api/v1/admin/groups/research", "admin", `{"cohort":"research-pool"}`), 400, `ClusterQueue \"default-cq\" is not in cohort \"research-pool\"`)
	checkRequest(t, h, bear("PATCH", "/api/v1/admin/groups/research", "admin", `{"cluster_queue":"research-cq","cohort":"missing-cohort"}`), 400, `ClusterQueue \"research-cq\" is not in cohort \"missing-cohort\"`)
	if g, err := db.GroupByID(ctx, "research"); err != nil || g.ClusterQueue != "" || g.Cohort != "" {
		t.Fatalf("a refused binding was saved: %+v, %v", g, err)
	}
	checkRequest(t, h, bear("PATCH", "/api/v1/admin/groups/research", "admin", `{"cluster_queue":"research-cq","cohort":"research-pool","allowed_datasets":["open"]}`), 204, "")
	checkRequest(t, h, bear("GET", "/api/v1/datasets?group=research", "alice", ""), 200, `[{"name":"open","mount_path":"/data/open"}]`)
	w = checkRequest(t, h, bear("GET", "/api/v1/artifacts?group=research", "alice", ""), 200, `"static-open"`)
	if strings.Contains(w.Body.String(), "static-lab-only") {
		t.Fatalf("research artifacts include a dataset outside its allowlist: %s", w.Body)
	}
	// The next request moves the group's LocalQueue onto the bound ClusterQueue.
	w = checkRequest(t, h, bear("GET", "/api/v1/quota?group=research", "alice", ""), 200, "")
	if body := w.Body.String(); !strings.Contains(body, `"local_queue":{"name":"lq-research"`) || !strings.Contains(body, `"cluster_queue":{"name":"research-cq","cohort":"research-pool"`) {
		t.Fatalf("research quota = %s", body)
	}
	queues := dyn.Resource(tenant.KueueResource(cfg.Tenant.KueueAPIVersion, "localqueues")).Namespace(alice.Namespace)
	for name, target := range map[string]string{"lq-research": "research-cq", "lq-lab": cfg.Tenant.DefaultClusterQueue} {
		queue, err := queues.Get(ctx, name, meta.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if got, _, _ := unstructured.NestedString(queue.Object, "spec", "clusterQueue"); got != target {
			t.Errorf("%s targets %q, want %q", name, got, target)
		}
	}
	checkRequest(t, h, bear("POST", "/api/v1/jobs", "alice", groupJob(cfg, "denied", "research", `"lab-only"`)), 403, "FORBIDDEN")
	checkRequest(t, h, bear("PATCH", "/api/v1/admin/groups/research", "admin", `{"cohort":"missing-cohort"}`), 400, `ClusterQueue \"research-cq\" is not in cohort \"missing-cohort\"`)
	// A binding saved earlier stays as it was when its queue leaves the cohort. The reconciler
	// still refuses to use it, so the group's workloads fail closed until it is rebound.
	moved, err := dyn.Resource(clusterQueues).Get(ctx, "research-cq", meta.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	moved.Object["spec"] = map[string]any{"cohortName": "moved-pool"}
	if _, err := dyn.Resource(clusterQueues).Update(ctx, moved, meta.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	if g, err := db.GroupByID(ctx, "research"); err != nil || g.Cohort != "research-pool" {
		t.Fatalf("saved cohort = %q, %v", g.Cohort, err)
	}
	checkRequest(t, h, bear("GET", "/api/v1/admin/options", "admin", ""), 200, `{"name":"research-cq","cohort":"moved-pool"}`)
	checkRequest(t, h, bear("POST", "/api/v1/jobs", "alice", groupJob(cfg, "queue-unavailable", "research", `"open"`)), 503, "group queue is unavailable")
	checkRequest(t, h, bear("POST", "/api/v1/jobs", "alice", groupJob(cfg, "allowed", "lab", `"lab-only"`)), 201, "")
	w = checkRequest(t, h, bear("GET", "/api/v1/groups", "alice", ""), 200, "")
	if want := `[{"id":"lab","display_name":"lab","role":"member","default":true,"status":"active"},{"id":"research","display_name":"research","role":"member","default":false,"status":"active"}]`; w.Body.String() != want+"\n" {
		t.Fatalf("memberships = %s, want %s", w.Body, want)
	}
}
