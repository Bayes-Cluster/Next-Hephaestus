package server

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/auth"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/k8s"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/store"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/tenant"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
)

// TestGroupsFromBeforeDisplayNames serves a database written before groups had display names.
// Its IDs keep working and are shown until an administrator renames them, a rename leaves
// them, and a group created afterwards never takes one.
func TestGroupsFromBeforeDisplayNames(t *testing.T) {
	cfg, err := config.Load("../../configs/server.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Datasets = []config.Dataset{
		{DatasetInfo: api.DatasetInfo{Name: "open", MountPath: "/data/open"}, PVCName: "dataset-open", StorageClass: "shared-readonly", AllowedGroups: []string{"*"}},
		{DatasetInfo: api.DatasetInfo{Name: "lab-only", MountPath: "/data/lab-only"}, PVCName: "dataset-lab-only", StorageClass: "shared-readonly", AllowedGroups: []string{"lab"}},
	}
	cfg.Auth.AdminUsernames = []string{"admin"}
	cfg.Auth.DevStaticTokens = map[string]string{"alice-token": "alice", "admin-token": "admin"}
	v, err := auth.NewStaticVerifier(cfg.Auth)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	dsn := filepath.Join(t.TempDir(), "groups.db")
	db, err := store.Open(ctx, "sqlite", dsn)
	if err != nil {
		t.Fatal(err)
	}
	alice, err := db.UpsertIdentity(ctx, api.UserInfo{Issuer: "heph:dev-static", Subject: "alice", Username: "alice"}, true, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	// What the previous version leaves behind: groups known by their IDs, one of them
	// Alice's default group with a balance.
	raw, err := sql.Open("sqlite", dsn)
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		`INSERT INTO groups (id,display_name) VALUES ('lab','lab'),('legacy-0f1e2d3c','legacy-0f1e2d3c')`,
		`ALTER TABLE groups DROP COLUMN display_name`,
		`ALTER TABLE groups DROP COLUMN description`,
		`DELETE FROM schema_migrations WHERE name='group-names'`,
	} {
		if _, err := raw.ExecContext(ctx, stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	platform := api.UserInfo{Role: "admin"}
	if err := db.SetGroupMember(ctx, platform, "lab", alice.ID, "member"); err != nil {
		t.Fatal(err)
	}
	if err := db.SetDefaultGroup(ctx, alice.ID, "lab"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Credit(ctx, "lab", "grant", 125, "", "admin", ""); err != nil {
		t.Fatal(err)
	}
	for _, closer := range []interface{ Close() error }{raw, db} {
		if err := closer.Close(); err != nil {
			t.Fatal(err)
		}
	}
	if db, err = store.Open(ctx, "sqlite", dsn); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })

	client := fake.NewSimpleClientset()
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		k8s.JobSets: "JobSetList", k8s.Workflows: "WorkflowList",
	})
	h := New(cfg, v, tenant.New(client, dyn, cfg), k8s.New(client, dyn, cfg), nil, nil, Options{Store: db})
	bear := func(method, path, who, body string) *http.Request {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+who+"-token")
		return r
	}
	const groups, all, created, noContent = "/api/v1/groups", "/api/v1/admin/groups", http.StatusCreated, http.StatusNoContent
	routedThrough := func(name string) string {
		t.Helper()
		set, err := dyn.Resource(k8s.JobSets).Namespace(alice.Namespace).Get(ctx, name, meta.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		return set.GetLabels()["kueue.x-k8s.io/queue-name"] + " " + set.GetLabels()["next-hephaestus.io/group"]
	}

	// An existing group keeps its ID and is first shown by it.
	checkRequest(t, h, bear("GET", all, "admin", ""), 200, `[{"id":"lab","display_name":"lab","description":"",`)
	checkRequest(t, h, bear("GET", all, "admin", ""), 200, `{"id":"legacy-0f1e2d3c","display_name":"legacy-0f1e2d3c"`)
	checkRequest(t, h, bear("GET", groups, "alice", ""), 200, `[{"id":"lab","display_name":"lab","role":"member","default":true,"status":"active"}]`)
	checkRequest(t, h, bear("POST", "/api/v1/jobs", "alice", groupJob(cfg, "before", "", "")), created, "")
	if got := routedThrough("before"); got != "lq-lab lab" {
		t.Fatalf("queued through %q", got)
	}

	// A rename changes what the group is shown by. Its workloads, datasets, balance and
	// address all stay where they were.
	checkRequest(t, h, bear("PATCH", all+"/lab", "admin", `{"display_name":"Vision Lab","description":"Legged robots"}`), noContent, "")
	checkRequest(t, h, bear("GET", groups, "alice", ""), 200, `[{"id":"lab","display_name":"Vision Lab","role":"member","default":true,"status":"active"}]`)
	checkRequest(t, h, bear("GET", "/api/v1/billing/summary", "alice", ""), 200, `"group_id":"lab","display_name":"Vision Lab","mode"`)
	checkRequest(t, h, bear("GET", "/api/v1/billing/summary", "alice", ""), 200, `"balance_micros":125`)
	checkRequest(t, h, bear("GET", "/api/v1/admin/billing/summary", "admin", ""), 200, `"group_id":"lab","display_name":"Vision Lab","billing_state":"normal","balance_micros":125`)
	checkRequest(t, h, bear("GET", "/api/v1/datasets?group=lab", "alice", ""), 200, "lab-only")
	checkRequest(t, h, bear("POST", "/api/v1/jobs", "alice", groupJob(cfg, "renamed", "", "")), created, "")
	if got := routedThrough("renamed"); got != "lq-lab lab" {
		t.Fatalf("queued through %q", got)
	}

	// A group created afterwards is told apart from the ID that was kept, and a name that
	// spells no letters or digits still routes under the ID it is given.
	checkRequest(t, h, bear("POST", all, "admin", `{"display_name":"Lab","description":"Second lab"}`), created,
		`{"id":"lab-2","display_name":"Lab","description":"Second lab",`)
	w := checkRequest(t, h, bear("POST", all, "admin", `{"display_name":"视觉实验室"}`), created, `"display_name":"视觉实验室"`)
	var unnamed api.Group
	if err := json.Unmarshal(w.Body.Bytes(), &unnamed); err != nil || !config.ValidGroupID(unnamed.ID) || unnamed.ID == "lab" || unnamed.ID == "lab-2" {
		t.Fatalf("unnamed group = %+v, %v", unnamed, err)
	}
	checkRequest(t, h, bear("PUT", groups+"/"+unnamed.ID+"/members/"+alice.ID, "admin", `{"role":"member"}`), noContent, "")
	checkRequest(t, h, bear("POST", "/api/v1/jobs", "alice", groupJob(cfg, "unnamed", unnamed.ID, "")), created, "")
	if got, want := routedThrough("unnamed"), "lq-"+unnamed.ID+" "+unnamed.ID; got != want {
		t.Fatalf("queued through %q, want %q", got, want)
	}
	checkRequest(t, h, bear("GET", groups, "alice", ""), 200, `{"id":"`+unnamed.ID+`","display_name":"视觉实验室","role":"member","default":false,"status":"active"}`)
}
