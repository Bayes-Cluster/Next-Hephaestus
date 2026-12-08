package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/auth"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/k8s"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/tenant"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	batch "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
	ktesting "k8s.io/client-go/testing"
)

func TestSaveJobArtifact(t *testing.T) {
	ctx := t.Context()
	cfg, err := config.Load("../../configs/server.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Datasets = nil
	cfg.StoragePool.SharedStorageClass = "shared"
	cfg.Auth.DevStaticTokens = map[string]string{"alice-token": "alice", "bob-token": "bob", "carol-token": "carol"}
	verifier, err := auth.NewStaticVerifier(cfg.Auth)
	if err != nil {
		t.Fatal(err)
	}
	db := phase4Store(t)
	const ns, group = "u-alice", "lab"
	alice := joinGroup(t, db, "alice", group)
	bob := joinGroup(t, db, "bob", "other")
	carol := joinGroup(t, db, "carol", "third")
	if err := db.SetGroupMember(ctx, api.UserInfo{Role: "admin"}, group, carol.ID, "member"); err != nil {
		t.Fatal(err)
	}
	hourAgo := time.Now().Add(-time.Hour)
	for _, record := range []api.JobRecord{
		{UID: "finished", TenantID: alice.ID, Group: group, Namespace: ns, Name: "train", Kind: api.KindJob,
			Status: "Succeeded", Terminal: true, CreatedAt: hourAgo, RunDirectory: "runs/train/finished"},
		{UID: "rerun", TenantID: alice.ID, Group: group, Namespace: ns, Name: "train", Kind: api.KindJob,
			Status: "Succeeded", Terminal: true, CreatedAt: hourAgo, RunDirectory: "runs/train/rerun"},
		{UID: "running", TenantID: alice.ID, Group: group, Namespace: ns, Name: "train", Kind: api.KindJob,
			Status: "Running", CreatedAt: time.Now(), RunDirectory: "runs/train/running"},
		{UID: "failed", TenantID: alice.ID, Group: group, Namespace: ns, Name: "eval", Kind: api.KindJob,
			Status: "Failed", Terminal: true, CreatedAt: hourAgo, RunDirectory: "runs/eval/1"},
		{UID: "bare", TenantID: alice.ID, Group: group, Namespace: ns, Name: "bare", Kind: api.KindJob,
			Status: "Succeeded", Terminal: true, CreatedAt: hourAgo},
		{UID: "foreign", TenantID: bob.ID, Group: "other", Namespace: bob.Namespace, Name: "train", Kind: api.KindJob,
			Status: "Succeeded", Terminal: true, CreatedAt: hourAgo, RunDirectory: "runs/train/bob"},
		{UID: "carol", TenantID: carol.ID, Group: "third", Namespace: carol.Namespace, Name: "train", Kind: api.KindJob,
			Status: "Succeeded", Terminal: true, CreatedAt: hourAgo, RunDirectory: "runs/train/carol"},
		{UID: "carol-lab", TenantID: carol.ID, Group: group, Namespace: carol.Namespace, Name: "train", Kind: api.KindJob,
			Status: "Succeeded", Terminal: true, CreatedAt: hourAgo, RunDirectory: "runs/train/carol-lab"},
	} {
		if err := db.RecordJob(ctx, record); err != nil {
			t.Fatal(err)
		}
	}
	client := fake.NewSimpleClientset(&corev1.Pod{ObjectMeta: meta.ObjectMeta{Name: "train-pod", Namespace: ns}})
	if err := client.CoreV1().Pods(ns).Delete(ctx, "train-pod", meta.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	dyn := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme())
	h := New(cfg, verifier, tenant.New(client, dyn, cfg), k8s.New(client, dyn, cfg), nil, nil, Options{Store: db})
	t.Run("browse retained output", func(t *testing.T) {
		request := func(who, uri string, status int) {
			t.Helper()
			r := httptest.NewRequest("GET", uri, nil)
			r.Header.Set("Authorization", "Bearer "+who+"-token")
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != status {
				t.Errorf("%s %s = %d %s, want %d", who, uri, w.Code, w.Body, status)
			}
		}
		const uri = "/api/v1/job-history/"
		request("carol", uri+"finished/files?group=lab", http.StatusNotFound)
		request("alice", uri+"bare/files?group=lab", http.StatusNotFound)
		request("alice", uri+"finished/files?group=lab&path=../rerun", http.StatusBadRequest)
		_, version, err := db.CreateArtifact(ctx, alice.ID, "alice", "model", "browse-fixture", "", nil)
		if err != nil {
			t.Fatal(err)
		}
		request("carol", "/api/v1/artifact-versions/"+version.ID+"/files?group=lab", http.StatusNotFound)
		client.ClearActions()
		client.PrependReactor("create", "jobs", func(action ktesting.Action) (bool, runtime.Object, error) {
			job := action.(ktesting.CreateAction).GetObject().(*batch.Job)
			if strings.HasPrefix(job.Name, "browse-") {
				return true, nil, errors.New("fixture: helper unavailable")
			}
			return false, nil, nil
		})
		request("alice", uri+"finished/files?group=lab", http.StatusServiceUnavailable)
		found := false
		for _, action := range client.Actions() {
			if !action.Matches("create", "jobs") {
				continue
			}
			job := action.(ktesting.CreateAction).GetObject().(*batch.Job)
			spec := job.Spec.Template.Spec
			found = slices.Contains(spec.Containers[0].Args, "runs/train/finished") &&
				spec.Containers[0].VolumeMounts[0].ReadOnly && spec.Volumes[0].PersistentVolumeClaim.ReadOnly
		}
		if !found {
			t.Fatal("historical Job did not address its run directory through a read-only helper")
		}
		request("alice", uri+"finished/files?group=lab&download=true", http.StatusBadRequest)
		request("alice", uri+"finished/files?group=lab&download=true&preview=true&path=out", http.StatusBadRequest)
		request("alice", uri+"finished/files?group=lab&download=true&offset=1&path=out", http.StatusBadRequest)
		request("alice", uri+"finished/files?group=lab&download=true&path=../rerun", http.StatusBadRequest)
		request("carol", "/api/v1/artifact-versions/"+version.ID+"/files?group=lab&download=true&path=weights.bin", http.StatusNotFound)
		request("alice", uri+"finished/files?group=lab&path=out/weights.bin&download=true", http.StatusServiceUnavailable)
		dumped := false
		for _, action := range client.Actions() {
			if !action.Matches("create", "jobs") {
				continue
			}
			job := action.(ktesting.CreateAction).GetObject().(*batch.Job)
			args := job.Spec.Template.Spec.Containers[0].Args
			dumped = dumped || (slices.Contains(args, "dump") && slices.Contains(args, "out/weights.bin") &&
				job.Spec.Template.Spec.Containers[0].VolumeMounts[0].ReadOnly)
		}
		if !dumped {
			t.Fatal("download did not run the dump helper against a read-only claim")
		}
	})
	const endpoint = "/api/v1/job-history/"
	const weights = `{"name":"weights","type":"model","idempotency_key":"`
	post := func(who, uid, at, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", endpoint+uid+"/artifact?group="+at, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+who+"-token")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	expect := func(who, uid, at, body string, status int, contains string) {
		t.Helper()
		if w := post(who, uid, at, body); w.Code != status || !strings.Contains(w.Body.String(), contains) {
			t.Errorf("%s saved %s in %s with %s: got %d %s, want %d with %q", who, uid, at, body, w.Code, w.Body, status, contains)
		}
	}
	saved := func(w *httptest.ResponseRecorder) api.ArtifactImport {
		t.Helper()
		var out api.ArtifactImport
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatalf("save response %d %s: %v", w.Code, w.Body, err)
		}
		return out
	}
	// versions lists the versions of the artifact named weights that a caller can write to.
	versions := func(who, at string) []api.ArtifactVersion {
		t.Helper()
		r := httptest.NewRequest("GET", "/api/v1/artifacts?type=model&q=weights&group="+at, nil)
		r.Header.Set("Authorization", "Bearer "+who+"-token")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		var page api.ArtifactPage
		if err := json.Unmarshal(w.Body.Bytes(), &page); err != nil || w.Code != http.StatusOK {
			t.Fatalf("listing = %d %s, %v", w.Code, w.Body, err)
		}
		for _, item := range page.Artifacts {
			if item.Name == "weights" && item.Owned {
				return item.Versions
			}
		}
		return nil
	}
	artifact := func(id string) api.Artifact {
		t.Helper()
		r := httptest.NewRequest("GET", "/api/v1/artifacts/"+id, nil)
		r.Header.Set("Authorization", "Bearer alice-token")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		var a api.Artifact
		if err := json.Unmarshal(w.Body.Bytes(), &a); err != nil || w.Code != http.StatusOK {
			t.Fatalf("artifact = %d %s, %v", w.Code, w.Body, err)
		}
		return a
	}

	// The run directory of a finished run becomes version 1 of a new artifact, created with the
	// description and tags of the save.
	w := post("alice", "finished", group, `{"name":"weights","type":"model","idempotency_key":"first","description":"Run 3f1c9a","tags":["LLM","llm"]}`)
	if out := saved(w); w.Code != http.StatusAccepted || out.Version.Version != 1 || out.Version.Status != "private" ||
		out.Version.Owner != "alice" || out.Version.Name != "weights" || out.Job != "artifact-import-"+out.Version.ID ||
		out.Version.Import == nil || *out.Version.Import != (api.ArtifactImportState{Status: "importing", JobUID: "finished"}) {
		t.Fatalf("save = %d %s", w.Code, w.Body)
	}
	first := saved(w).Version
	if a := artifact(first.ArtifactID); a.Description != "Run 3f1c9a" || !slices.Equal(a.Tags, []string{"llm"}) {
		t.Fatalf("artifact the save created = %+v", a)
	}
	if listed := versions("alice", group); len(listed) != 1 || listed[0].ID != first.ID || listed[0].Import == nil || listed[0].Import.Status != "importing" {
		t.Fatalf("listing after the first save = %+v", listed)
	}

	// Only the recorded import fills a saved version: a manual import cannot supply its transfer Job.
	manual := httptest.NewRequest("POST", "/api/v1/artifacts/"+first.ArtifactID+"/import?group="+group, strings.NewReader(`{"version":1,"source":"workspace:other"}`))
	manual.Header.Set("Authorization", "Bearer alice-token")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, manual)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "saved job") {
		t.Fatalf("manual import of a saved version = %d %s, want 409", w.Code, w.Body)
	}

	// A retry and concurrent duplicates with the same key return that version.
	for range 2 {
		if again := saved(post("alice", "finished", group, weights+`first"}`)); again.Version.ID != first.ID {
			t.Fatalf("retry stored version %+v, want %s", again.Version, first.ID)
		}
	}
	const retries = 8
	results := make([]api.ArtifactImport, retries)
	var wg sync.WaitGroup
	for i := range retries {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i] = saved(post("alice", "failed", group, weights+`retry"}`))
		}()
	}
	wg.Wait()
	for _, result := range results {
		if result.Version.ID == first.ID || result.Version.ID != results[0].Version.ID || result.Version.Version != 2 {
			t.Fatalf("concurrent retries stored %+v, want one new version", results)
		}
	}
	// Another run of the same job name is another source and another version. A save into an
	// existing artifact leaves its description and tags as they are.
	rerunBody := `{"name":"weights","type":"model","idempotency_key":"rerun","description":"changed","tags":["changed"]}`
	if rerun := saved(post("alice", "rerun", group, rerunBody)); rerun.Version.Version != 3 || rerun.Version.Import.JobUID != "rerun" {
		t.Fatalf("save of the rerun = %+v", rerun)
	}
	if a := artifact(first.ArtifactID); a.Description != "Run 3f1c9a" || !slices.Equal(a.Tags, []string{"llm"}) {
		t.Fatalf("artifact after a save into it = %+v", a)
	}
	if listed := versions("alice", group); len(listed) != 3 {
		t.Fatalf("listing after the retries = %+v", listed)
	}
	imports, err := db.ArtifactImports(ctx)
	if err != nil || len(imports) != 3 || imports[0].Source != "workspace:runs/train/finished" ||
		imports[1].Source != "workspace:runs/eval/1" || imports[2].Source != "workspace:runs/train/rerun" {
		t.Fatalf("queued imports = %+v, %v", imports, err)
	}
	// A request records the import; the transfer loop, not the request, queues its Job.
	if queued, err := client.BatchV1().Jobs(ns).List(ctx, meta.ListOptions{}); err != nil || len(queued.Items) != 0 {
		t.Fatalf("saves queued Jobs themselves: %+v, %v", queued.Items, err)
	}

	// A key names one save: another job or artifact under it is a conflict.
	expect("alice", "rerun", group, weights+`first"}`, http.StatusConflict, "already used for another save")
	expect("alice", "finished", group, `{"name":"other","type":"model","idempotency_key":"first"}`, http.StatusConflict, "already used for another save")
	// Only a finished run of the caller's tenant that retained its directory can be saved.
	expect("alice", "running", group, weights+`running"}`, http.StatusConflict, "job has not finished")
	expect("alice", "bare", group, weights+`bare"}`, http.StatusNotFound, "run has no retained working directory")
	expect("alice", "unknown", group, weights+`unknown"}`, http.StatusNotFound, "job not found")
	expect("alice", "foreign", group, weights+`foreign"}`, http.StatusNotFound, "job not found")
	expect("alice", "foreign", "other", weights+`foreign"}`, http.StatusNotFound, "group not found")
	expect("bob", "carol", group, weights+`carol"}`, http.StatusNotFound, "group not found")
	// The same UID belongs to its own tenant only.
	if out := saved(post("bob", "foreign", "other", weights+`foreign"}`)); out.Version.Version != 1 || out.Version.Owner != "bob" || out.Version.Import.JobUID != "foreign" {
		t.Fatalf("save by the owning tenant = %+v", out)
	}
	// A refused request leaves no trace for a later save with the same key.
	if w := post("alice", "finished", group, weights+`bare"}`); saved(w).Version.Version != 4 {
		t.Fatalf("save with the key of a refused request = %d %s", w.Code, w.Body)
	}
	for body, message := range map[string]string{
		`{"name":"Weights","type":"model","idempotency_key":"x"}`:                                "RFC 1123 label",
		`{"name":"weights","type":"image","idempotency_key":"x"}`:                                "dataset or model",
		`{"name":"weights","type":"model","idempotency_key":""}`:                                 "idempotency_key",
		`{"name":"weights","type":"model","idempotency_key":"a b"}`:                              "idempotency_key",
		`{"name":"weights","type":"model","idempotency_key":"` + strings.Repeat("k", 129) + `"}`: "idempotency_key",
		`{"name":"weights","type":"model","group_id":"third","idempotency_key":"x"}`:             "job's group",
		`{"name":"weights","type":"model","idempotency_key":"x","tags":["Not a label"]}`:         "RFC 1123 labels",
	} {
		expect("alice", "finished", group, body, http.StatusBadRequest, message)
	}

	// A group artifact takes the job's group as owner, and only its creating tenant writes to it.
	w = post("alice", "finished", group, `{"name":"shared","type":"model","group_id":"lab","idempotency_key":"group"}`)
	if out := saved(w); w.Code != http.StatusAccepted || out.Version.Owner != "group/lab" || out.Version.ArtifactID == first.ArtifactID {
		t.Fatalf("group save = %d %s", w.Code, w.Body)
	}
	expect("carol", "carol-lab", group, `{"name":"shared","type":"model","group_id":"lab","idempotency_key":"carol"}`, http.StatusForbidden, "is not writable by this tenant")

	// Without the shared pool or the workspace claim there is nothing to import into or from.
	noPool := *cfg
	noPool.StoragePool.SharedStorageClass = ""
	withoutPool := New(&noPool, verifier, tenant.New(client, dyn, &noPool), k8s.New(client, dyn, &noPool), nil, nil, Options{Store: db})
	r := httptest.NewRequest("POST", endpoint+"finished/artifact?group="+group, strings.NewReader(weights+`pool"}`))
	r.Header.Set("Authorization", "Bearer alice-token")
	checkRequest(t, withoutPool, r, http.StatusServiceUnavailable, "storage_pool.shared_storage_class")
	bareClient, bareDynamic := fake.NewSimpleClientset(), dynamicfake.NewSimpleDynamicClient(runtime.NewScheme())
	s := server{cfg: cfg, db: db, tenants: tenant.New(bareClient, bareDynamic, cfg), jobs: k8s.New(bareClient, bareDynamic, cfg)}
	_, err = s.doSaveJobArtifact(ctx, api.UserInfo{TenantID: alice.ID, Namespace: ns}, group, "finished",
		api.SaveJobArtifactRequest{CreateArtifactRequest: api.CreateArtifactRequest{Name: "weights", Type: "model"}, IdempotencyKey: "claimless"})
	var detail api.Error
	if !errors.As(err, &detail) || detail.Code != "NOT_FOUND" || detail.Message != "workspace volume not found" {
		t.Fatalf("save without the workspace claim = %v, want NOT_FOUND", err)
	}
	if listed := versions("alice", group); len(listed) != 4 {
		t.Fatalf("refused saves left versions behind: %+v", listed)
	}
}
