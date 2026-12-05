package server

import (
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/auth"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/k8s"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/storage"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/tenant"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	batch "k8s.io/api/batch/v1"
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
	scanned, err := storage.ScanJobMetrics(ctx, mount, "run", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SaveJobMetrics(ctx, uid, 0, scanned); err != nil {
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
	s := server{cfg: cfg, auth: verifier, db: db, tenants: tenant.New(client, dyn, cfg), jobs: k8s.New(client, dyn, cfg),
		identities: &identityCache{}, ensures: &ensureCache{}, signer: auth.NewSigner(cfg.Web.SigningKey, cfg.Web.PreviousSigningKeys...),
		browseSlots: make(chan struct{}, 4), metricSlots: make(chan struct{}, 4)}
	metricsRoute := s.protected(s.jobHistoryMetrics)
	filesRoute := s.protected(s.withBrowseBudget(s.browseJob))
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
		!strings.Contains(w.Body.String(), `"points":[{"tag":"loss","step":7`) {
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

	// A saturated browse budget does not keep the metric scan from running.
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
	if w := request(metricsPattern, metricsRoute, metricsURI, uid); w.Code != http.StatusOK {
		t.Fatalf("metrics under a full browse budget = %d %s", w.Code, w.Body)
	}
	if n := helperCreates(); n != 1 {
		t.Fatalf("metrics under a full browse budget made %d helper job creates, want 1", n)
	}
}
