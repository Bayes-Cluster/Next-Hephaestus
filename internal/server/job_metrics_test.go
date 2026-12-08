package server

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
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
	batch "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
	ktesting "k8s.io/client-go/testing"
)

// The metric scan draws from its own budget: browse traffic neither starves it nor the
// other way around.
func TestMetricScanBudget(t *testing.T) {
	ctx := t.Context()
	cfg, err := config.Load("../../configs/server.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Auth.DevStaticTokens = map[string]string{"alice-token": "alice"}
	verifier, err := auth.NewStaticVerifier(cfg.Auth)
	if err != nil {
		t.Fatal(err)
	}
	db := phase4Store(t)
	const ns, group, uid = "u-alice", "lab", "scanned"
	alice := joinGroup(t, db, "alice", group)
	if err := db.RecordJob(ctx, api.JobRecord{UID: uid, TenantID: alice.ID, Group: group, Namespace: ns,
		Name: "train", Kind: api.KindJob, Status: "Succeeded", Terminal: true, CreatedAt: time.Now().Add(-time.Hour),
		RunDirectory: "runs/train/scanned"}); err != nil {
		t.Fatal(err)
	}
	// Two TensorBoard Event records with masked CRC32C, for loss at steps 7 and 8.
	events, err := hex.DecodeString("11000000000000009d6db52e10072a0d0a0b0a046c6f7373150000003f704ded7c" +
		"11000000000000009d6db52e10082a0d0a0b0a046c6f7373150000000023f2c099")
	if err != nil {
		t.Fatal(err)
	}
	mount := t.TempDir()
	if err := os.Mkdir(filepath.Join(mount, "run"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mount, "run", "events.out.tfevents.fixture"), events, 0600); err != nil {
		t.Fatal(err)
	}
	scanned, err := storage.ScanJobMetrics(ctx, mount, "run", nil, 16)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.SaveJobMetrics(ctx, uid, 0, scanned, store.MetricPending); err != nil {
		t.Fatal(err)
	}

	client := fake.NewSimpleClientset()
	client.PrependReactor("create", "jobs", func(action ktesting.Action) (bool, runtime.Object, error) {
		job := action.(ktesting.CreateAction).GetObject().(*batch.Job)
		if strings.HasPrefix(job.Name, "browse-") {
			return true, nil, errors.New("fixture: helper unavailable")
		}
		return false, nil, nil
	})
	dyn := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme())
	jobs := k8s.New(client, dyn, cfg)
	s := server{cfg: cfg, auth: verifier, db: db, tenants: tenant.New(client, dyn, cfg), jobs: jobs,
		collector: jobs.Transfers, identities: &identityCache{}, ensures: &ensureCache{},
		signer:      auth.NewSigner(cfg.Web.SigningKey, cfg.Web.PreviousSigningKeys...),
		browseSlots: make(chan struct{}, 4), metricSlots: make(chan struct{}, 4)}
	metricsRoute := s.protect(accessPending, s.jobHistoryMetrics)
	filesRoute := s.protect(accessActive, s.withBrowseBudget(s.browseJob))
	const (
		metricsPattern = "GET /api/v1/job-history/{uid}/metrics"
		filesPattern   = "GET /api/v1/job-history/{uid}/files"
		metricsURI     = "/api/v1/job-history/scanned/metrics?group=lab"
	)

	helperCreates := func() int {
		t.Helper()
		n := 0
		for _, action := range client.Actions() {
			if !action.Matches("create", "jobs") {
				continue
			}
			job := action.(ktesting.CreateAction).GetObject().(*batch.Job)
			if strings.HasPrefix(job.Name, "browse-") {
				n++
			}
		}
		return n
	}
	request := func(pattern string, next http.HandlerFunc, uri, pathUID string) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest("GET", uri, nil)
		r.Header.Set("Authorization", "Bearer alice-token")
		r.Pattern = pattern
		r.SetPathValue("uid", pathUID)
		w := httptest.NewRecorder()
		client.ClearActions()
		next.ServeHTTP(w, r)
		return w
	}

	// A saturated metric budget skips the scan and serves the persisted points.
	for range 4 {
		s.metricSlots <- struct{}{}
	}
	t.Cleanup(func() {
		for range 4 {
			select {
			case <-s.metricSlots:
			default:
			}
		}
	})
	if w := request(metricsPattern, metricsRoute, metricsURI, uid); w.Code != http.StatusOK ||
		!strings.Contains(w.Body.String(), `"points":[{"tag":"loss","step":7`) ||
		!strings.Contains(w.Body.String(), `"collection":"pending"`) {
		t.Fatalf("metrics under a full metric budget = %d %s", w.Code, w.Body)
	}
	if n := helperCreates(); n != 0 {
		t.Fatalf("metrics under a full metric budget made %d helper job creates", n)
	}
	// Browsing still gets its own slot while every metric slot is busy.
	if w := request(filesPattern, filesRoute, "/api/v1/job-history/absent/files?group=lab", "absent"); w.Code != http.StatusNotFound ||
		!strings.Contains(w.Body.String(), "job not found") {
		t.Fatalf("browse under a full metric budget = %d %s", w.Code, w.Body)
	}
	for range 4 {
		<-s.metricSlots
	}

	// A saturated browse budget does not keep the metric scan from running. The helper
	// fails, so the request reports failed after one attempt.
	for range 4 {
		s.browseSlots <- struct{}{}
	}
	t.Cleanup(func() {
		for range 4 {
			select {
			case <-s.browseSlots:
			default:
			}
		}
	})
	if w := request(metricsPattern, metricsRoute, metricsURI, uid); w.Code != http.StatusOK ||
		!strings.Contains(w.Body.String(), `"collection":"failed"`) {
		t.Fatalf("metrics under a full browse budget = %d %s", w.Code, w.Body)
	}
	if n := helperCreates(); n != 1 {
		t.Fatalf("metrics under a full browse budget made %d helper job creates, want 1", n)
	}
}

// The REST limit contract survived the MCP extraction: an explicit ?limit=0 is refused,
// ?limit=abc on a missing uid still answers NOT_FOUND because the job lookup runs first, and
// only an absent limit takes the 500-point default. The MCP tool keeps the 0-is-default rule.
func TestJobHistoryMetricsLimitContract(t *testing.T) {
	ctx := t.Context()
	cfg, err := config.Load("../../configs/server.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Auth.DevStaticTokens = map[string]string{"alice-token": "alice"}
	verifier, err := auth.NewStaticVerifier(cfg.Auth)
	if err != nil {
		t.Fatal(err)
	}
	db := phase4Store(t)
	const ns, group, uid = "u-alice", "lab", "limited"
	alice := joinGroup(t, db, "alice", group)
	if err := db.RecordJob(ctx, api.JobRecord{UID: uid, TenantID: alice.ID, Group: group, Namespace: ns,
		Name: "train", Kind: api.KindJob, Status: "Succeeded", Terminal: true, CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SaveJobMetrics(ctx, uid, 0, storage.MetricBatch{More: false,
		Points: []storage.TFScalar{{Tag: "loss", Step: 1, Value: 0.5, WallTime: 1}}}, store.MetricComplete); err != nil {
		t.Fatal(err)
	}
	client := fake.NewSimpleClientset()
	dyn := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme())
	s := server{cfg: cfg, auth: verifier, db: db, tenants: tenant.New(client, dyn, cfg), jobs: k8s.New(client, dyn, cfg),
		collector: collectorFunc(func(context.Context, string, string, map[string]storage.MetricCursor, int) (storage.MetricBatch, error) {
			t.Error("a job without a run directory must not scan")
			return storage.MetricBatch{}, errors.New("unreachable")
		}),
		identities: &identityCache{}, ensures: &ensureCache{},
		signer:      auth.NewSigner(cfg.Web.SigningKey, cfg.Web.PreviousSigningKeys...),
		browseSlots: make(chan struct{}, 4), metricSlots: make(chan struct{}, 4)}
	route := s.protect(accessPending, s.jobHistoryMetrics)
	request := func(pathUID, uri string) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest("GET", uri, nil)
		r.Header.Set("Authorization", "Bearer alice-token")
		r.Pattern = "GET /api/v1/job-history/{uid}/metrics"
		r.SetPathValue("uid", pathUID)
		w := httptest.NewRecorder()
		route.ServeHTTP(w, r)
		return w
	}
	if w := request(uid, "/api/v1/job-history/"+uid+"/metrics?group=lab&limit=0"); w.Code != http.StatusBadRequest ||
		!strings.Contains(w.Body.String(), "metrics limit must be between 1 and 500") {
		t.Fatalf("explicit limit=0 = %d %s, want 400", w.Code, w.Body)
	}
	if w := request("ghost", "/api/v1/job-history/ghost/metrics?group=lab&limit=abc"); w.Code != http.StatusNotFound ||
		!strings.Contains(w.Body.String(), "job not found") {
		t.Fatalf("bad limit on a missing uid = %d %s, want the NOT_FOUND the base route answered", w.Code, w.Body)
	}
	if w := request(uid, "/api/v1/job-history/"+uid+"/metrics?group=lab&limit=abc"); w.Code != http.StatusBadRequest ||
		!strings.Contains(w.Body.String(), "metrics limit must be between 1 and 500") {
		t.Fatalf("limit=abc = %d %s, want 400", w.Code, w.Body)
	}
	if w := request(uid, "/api/v1/job-history/"+uid+"/metrics?group=lab"); w.Code != http.StatusOK ||
		!strings.Contains(w.Body.String(), `"step":1`) {
		t.Fatalf("absent limit = %d %s, want the default page", w.Code, w.Body)
	}
}

// collectorFunc adapts a scripted scan into the metricCollector interface.
type collectorFunc func(ctx context.Context, ns, dir string, cursors map[string]storage.MetricCursor, allowance int) (storage.MetricBatch, error)

func (f collectorFunc) CollectJobMetrics(ctx context.Context, ns, dir string, cursors map[string]storage.MetricCursor, allowance int) (storage.MetricBatch, error) {
	return f(ctx, ns, dir, cursors, allowance)
}

// TestJobMetricsCollection drives collection states: a terminal job advances up to three
// scans per request until the collector reports everything read, live jobs scan once, and
// the reported status comes from the scans or, when none ran, from the persisted state.
// The scripted collector stands in for the helper because the fake clientset cannot serve
// logs with real scan output.
func TestJobMetricsCollection(t *testing.T) {
	ctx := t.Context()
	cfg, err := config.Load("../../configs/server.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Auth.DevStaticTokens = map[string]string{"alice-token": "alice"}
	verifier, err := auth.NewStaticVerifier(cfg.Auth)
	if err != nil {
		t.Fatal(err)
	}
	db := phase4Store(t)
	const ns, group = "u-alice", "lab"
	alice := joinGroup(t, db, "alice", group)

	record := func(uid, status string, terminal bool) {
		t.Helper()
		if err := db.RecordJob(ctx, api.JobRecord{UID: uid, TenantID: alice.ID, Group: group, Namespace: ns,
			Name: "train", Kind: api.KindJob, Status: status, Terminal: terminal, CreatedAt: time.Now().Add(-time.Hour),
			RunDirectory: "runs/train/" + uid}); err != nil {
			t.Fatal(err)
		}
	}
	build := func(collector metricCollector) (server, *fake.Clientset) {
		t.Helper()
		client := fake.NewSimpleClientset()
		if _, err := client.CoreV1().PersistentVolumeClaims(ns).Create(ctx, &corev1.PersistentVolumeClaim{
			ObjectMeta: meta.ObjectMeta{Name: cfg.Tenant.Workspace.Name, Namespace: ns},
		}, meta.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
		client.PrependReactor("create", "jobs", func(action ktesting.Action) (bool, runtime.Object, error) {
			if job, ok := action.(ktesting.CreateAction).GetObject().(*batch.Job); ok && strings.HasPrefix(job.Name, "browse-") {
				return true, nil, errors.New("fixture: helper unavailable")
			}
			return false, nil, nil
		})
		dyn := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme())
		jobs := k8s.New(client, dyn, cfg)
		return server{cfg: cfg, auth: verifier, db: db, tenants: tenant.New(client, dyn, cfg), jobs: jobs,
			collector: collector, identities: &identityCache{}, ensures: &ensureCache{},
			signer:      auth.NewSigner(cfg.Web.SigningKey, cfg.Web.PreviousSigningKeys...),
			browseSlots: make(chan struct{}, 4), metricSlots: make(chan struct{}, 4)}, client
	}
	request := func(s server, uid, query string) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest("GET", "/api/v1/job-history/"+uid+"/metrics?group="+group+query, nil)
		r.Header.Set("Authorization", "Bearer alice-token")
		r.Pattern = "GET /api/v1/job-history/{uid}/metrics"
		r.SetPathValue("uid", uid)
		w := httptest.NewRecorder()
		s.protect(accessPending, s.jobHistoryMetrics).ServeHTTP(w, r)
		return w
	}
	fixture := func(more bool, offset int64) storage.MetricBatch {
		out := storage.MetricBatch{Cursors: map[string]storage.MetricCursor{"k": {Offset: offset}}, More: more}
		for step := offset; step < offset+16; step++ {
			out.Points = append(out.Points, storage.TFScalar{Tag: "loss", Step: step, Value: 1, WallTime: 1})
		}
		return out
	}
	creates := func(client *fake.Clientset) (n int, allowance string) {
		t.Helper()
		for _, action := range client.Actions() {
			if !action.Matches("create", "jobs") {
				continue
			}
			job := action.(ktesting.CreateAction).GetObject().(*batch.Job)
			if !strings.HasPrefix(job.Name, "browse-") {
				continue
			}
			n++
			for _, container := range job.Spec.Template.Spec.Containers {
				if i := slices.Index(container.Args, "scan-job-metrics"); i >= 0 {
					allowance = container.Args[i+3]
				}
			}
		}
		return n, allowance
	}

	// A terminal job advances scan by scan and reports complete in the same request.
	record("converge", "Succeeded", true)
	calls := 0
	collect := func(_ context.Context, _, _ string, cursors map[string]storage.MetricCursor, allowance int) (storage.MetricBatch, error) {
		calls++
		if allowance != 256 {
			t.Errorf("terminal scan allowance = %d, want 256", allowance)
		}
		switch calls {
		case 1:
			if len(cursors) != 0 {
				t.Errorf("first scan cursors = %v, want none", cursors)
			}
			return fixture(true, 0), nil
		case 2:
			if len(cursors) != 1 || cursors["k"].Offset != 0 {
				t.Errorf("second scan cursors = %v, want the persisted cursor", cursors)
			}
			return fixture(false, 16), nil
		default:
			t.Errorf("terminal job scanned %d times in one request", calls)
			return storage.MetricBatch{}, errors.New("unreachable")
		}
	}
	s, _ := build(collectorFunc(collect))
	if w := request(s, "converge", ""); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"collection":"complete"`) {
		t.Fatalf("terminal convergence = %d %s", w.Code, w.Body)
	}
	if calls != 2 {
		t.Fatalf("terminal convergence scanned %d times, want 2", calls)
	}
	points, err := db.JobMetrics(ctx, "converge", nil, 500)
	if err != nil || len(points) != 32 {
		t.Fatalf("converged points = %d, err = %v", len(points), err)
	}
	if _, revision, status, err := db.JobMetricCursors(ctx, "converge"); err != nil || revision != 2 || status != store.MetricComplete {
		t.Fatalf("converged cursors revision = %d, status = %q, err = %v", revision, status, err)
	}

	// A collector that never finishes keeps the request pending after three scans.
	record("steady", "Succeeded", true)
	steady := 0
	s, _ = build(collectorFunc(func(_ context.Context, _, _ string, _ map[string]storage.MetricCursor, _ int) (storage.MetricBatch, error) {
		steady++
		return storage.MetricBatch{Cursors: map[string]storage.MetricCursor{"k": {Offset: int64(steady)}}, More: true}, nil
	}))
	if w := request(s, "steady", ""); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"collection":"pending"`) {
		t.Fatalf("steady pending = %d %s", w.Code, w.Body)
	}
	if steady != 3 {
		t.Fatalf("pending collection scanned %d times, want 3", steady)
	}

	// A save that loses a revision race to a concurrent live request must not report an
	// unpersisted status: the terminal loop continues from the winning cursors.
	record("raced", "Succeeded", true)
	raced := 0
	s, _ = build(collectorFunc(func(_ context.Context, _, _ string, cursors map[string]storage.MetricCursor, _ int) (storage.MetricBatch, error) {
		raced++
		if raced == 1 {
			// A concurrent live request saves first and wins the revision the server
			// is about to save at.
			_, rev, _, err := db.JobMetricCursors(ctx, "raced")
			if err != nil {
				return storage.MetricBatch{}, err
			}
			live := storage.MetricBatch{Cursors: map[string]storage.MetricCursor{"k": {Offset: 500}},
				Points: []storage.TFScalar{{Tag: "loss", Step: 500, Value: 1, WallTime: 1}}}
			if _, err := db.SaveJobMetrics(ctx, "raced", rev, live, store.MetricPending); err != nil {
				return storage.MetricBatch{}, err
			}
			return storage.MetricBatch{Cursors: map[string]storage.MetricCursor{"k": {Offset: 16}}, More: true}, nil
		}
		if len(cursors) != 1 || cursors["k"].Offset != 500 {
			t.Errorf("second scan cursors = %v, want the winning cursors", cursors)
		}
		return storage.MetricBatch{Cursors: map[string]storage.MetricCursor{"k": {Offset: 501}}, More: false}, nil
	}))
	w := request(s, "raced", "")
	if w.Code != http.StatusOK {
		t.Fatalf("raced status = %d %s", w.Code, w.Body)
	}
	_, revision, status, err := db.JobMetricCursors(ctx, "raced")
	if err != nil {
		t.Fatal(err)
	}
	var page struct {
		Collection string `json:"collection"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &page); err != nil {
		t.Fatal(err)
	}
	if page.Collection != status {
		t.Fatalf("raced response says %q, persisted %q (body %s)", page.Collection, status, w.Body)
	}
	if raced != 2 {
		t.Fatalf("raced collection scanned %d times, want 2", raced)
	}
	if status != store.MetricComplete || revision != 2 {
		t.Fatalf("raced job did not converge: revision %d, status %q", revision, status)
	}

	// A terminal scan that finds unread data but cannot make progress is a failure, and
	// the request stops after it instead of launching the remaining helpers.
	record("stalled", "Succeeded", true)
	stuck := 0
	s, _ = build(collectorFunc(func(_ context.Context, _, _ string, _ map[string]storage.MetricCursor, _ int) (storage.MetricBatch, error) {
		stuck++
		return storage.MetricBatch{More: true, Stalled: true}, nil
	}))
	if w := request(s, "stalled", ""); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"collection":"failed"`) {
		t.Fatalf("stalled collection = %d %s", w.Code, w.Body)
	}
	if stuck != 1 {
		t.Fatalf("stalled collection scanned %d times, want 1", stuck)
	}
	if _, _, status, err := db.JobMetricCursors(ctx, "stalled"); err != nil || status != store.MetricFailed {
		t.Fatalf("stalled persisted status = %q, err = %v", status, err)
	}
	// A later request that makes progress converges.
	s, _ = build(collectorFunc(func(_ context.Context, _, _ string, _ map[string]storage.MetricCursor, _ int) (storage.MetricBatch, error) {
		return fixture(false, 0), nil
	}))
	if w := request(s, "stalled", ""); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"collection":"complete"`) {
		t.Fatalf("recovered collection = %d %s", w.Code, w.Body)
	}

	// A saturated metric budget serves the persisted status and scans nothing.
	record("parked", "Succeeded", true)
	if _, err := db.SaveJobMetrics(ctx, "parked", 0, fixture(true, 0), store.MetricPending); err != nil {
		t.Fatal(err)
	}
	s, client := build(collectorFunc(func(context.Context, string, string, map[string]storage.MetricCursor, int) (storage.MetricBatch, error) {
		t.Error("a saturated metric budget must not scan")
		return storage.MetricBatch{}, errors.New("unreachable")
	}))
	for range 4 {
		s.metricSlots <- struct{}{}
	}
	if w := request(s, "parked", ""); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"collection":"pending"`) {
		t.Fatalf("parked status = %d %s", w.Code, w.Body)
	}
	if n, _ := creates(client); n != 0 {
		t.Fatalf("parked collection made %d helper job creates", n)
	}
	for range 4 {
		<-s.metricSlots
	}

	// A terminal job whose persisted status is complete never scans again.
	record("done", "Succeeded", true)
	if _, err := db.SaveJobMetrics(ctx, "done", 0, fixture(false, 0), store.MetricComplete); err != nil {
		t.Fatal(err)
	}
	var done *fake.Clientset
	s, done = build(collectorFunc(func(context.Context, string, string, map[string]storage.MetricCursor, int) (storage.MetricBatch, error) {
		t.Error("a complete terminal job must not scan")
		return storage.MetricBatch{}, errors.New("unreachable")
	}))
	if w := request(s, "done", ""); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"collection":"complete"`) {
		t.Fatalf("complete terminal = %d %s", w.Code, w.Body)
	}
	if n, _ := creates(done); n != 0 {
		t.Fatalf("complete terminal made %d helper job creates", n)
	}
	// ?refresh=true forces exactly one scan attempt; the fixture helper is unavailable, so
	// the forced scan reports failed.
	s, client = build(nil)
	s.collector = s.jobs.Transfers
	if w := request(s, "done", "&refresh=true"); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"collection":"failed"`) {
		t.Fatalf("forced refresh = %d %s", w.Code, w.Body)
	}
	if n, allowance := creates(client); n != 1 || allowance != "256" {
		t.Fatalf("forced refresh made %d creates with allowance %q, want 1 of 256", n, allowance)
	}

	// A failing helper reports failed and keeps the cursors for the next attempt; a failed
	// status keeps rescanning, because the failure can come from a transient outage.
	record("broken", "Succeeded", true)
	if _, err := db.SaveJobMetrics(ctx, "broken", 0, storage.MetricBatch{Cursors: map[string]storage.MetricCursor{"k": {Offset: 7}}}, store.MetricPending); err != nil {
		t.Fatal(err)
	}
	s, client = build(nil)
	s.collector = s.jobs.Transfers
	if w := request(s, "broken", ""); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"collection":"failed"`) {
		t.Fatalf("failed helper = %d %s", w.Code, w.Body)
	}
	if n, allowance := creates(client); n != 1 || allowance != "256" {
		t.Fatalf("failed helper made %d creates with allowance %q, want 1 of 256", n, allowance)
	}
	cursors, _, status, err := db.JobMetricCursors(ctx, "broken")
	if err != nil || status != store.MetricFailed || cursors["k"].Offset != 7 {
		t.Fatalf("after failure cursors = %v, status = %q, err = %v", cursors, status, err)
	}
	if w := request(s, "broken", ""); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"collection":"failed"`) {
		t.Fatalf("rescanned failure = %d %s", w.Code, w.Body)
	}
	if n, _ := creates(client); n != 2 {
		t.Fatalf("failed status rescans made %d creates, want 2", n)
	}

	// A live job scans once with the small per-file allowance.
	record("live", "Running", false)
	s, client = build(nil)
	s.collector = s.jobs.Transfers
	if w := request(s, "live", ""); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"collection":"failed"`) {
		t.Fatalf("live helper = %d %s", w.Code, w.Body)
	}
	if n, allowance := creates(client); n != 1 || allowance != "16" {
		t.Fatalf("live job made %d creates with allowance %q, want 1 of 16", n, allowance)
	}

	// Paginated requests never scan and carry the persisted status.
	record("paged", "Succeeded", true)
	if _, err := db.SaveJobMetrics(ctx, "paged", 0, fixture(false, 0), store.MetricComplete); err != nil {
		t.Fatal(err)
	}
	s, _ = build(collectorFunc(func(context.Context, string, string, map[string]storage.MetricCursor, int) (storage.MetricBatch, error) {
		t.Error("a paginated request must not scan")
		return storage.MetricBatch{}, errors.New("unreachable")
	}))
	after := base64.RawURLEncoding.EncodeToString([]byte(`{"tag":"loss","step":5}`))
	if w := request(s, "paged", "&after="+after); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"collection":"complete"`) {
		t.Fatalf("paged status = %d %s", w.Code, w.Body)
	}
}
