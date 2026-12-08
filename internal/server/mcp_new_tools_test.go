package server

import (
	"encoding/json"
	"net/http"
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

// The tools answer through the same router as REST: reads return typed objects with the
// arrays the schema requires, and failures carry the API error codes.
func TestMCPNewTools(t *testing.T) {
	cfg, err := config.Load("../../configs/server.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Web.PublicURL = "https://heph.example.com"
	cfg.Auth.IssuerURL = "https://identity.example.com"
	cfg.Tenant.AutoApprove = true
	cfg.StoragePool.SharedStorageClass = "juicefs-sc"
	cfg.Auth.DevStaticTokens = map[string]string{"alice-token": "alice"}
	verifier, err := auth.NewStaticVerifier(cfg.Auth)
	if err != nil {
		t.Fatal(err)
	}
	db := phase4Store(t)
	alice, err := db.UpsertIdentity(t.Context(), api.UserInfo{Issuer: "heph:dev-static", Subject: "alice", Username: "alice"}, true, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.CreateGroup(t.Context(), api.CreateGroupRequest{DisplayName: "lab"}, "admin"); err != nil {
		t.Fatal(err)
	}
	if err := db.SetGroupMember(t.Context(), api.UserInfo{Role: "admin"}, "lab", alice.ID, "member"); err != nil {
		t.Fatal(err)
	}
	if err := db.SetDefaultGroup(t.Context(), alice.ID, "lab"); err != nil {
		t.Fatal(err)
	}
	client := fake.NewSimpleClientset()
	dyn := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme())
	handler := New(cfg, verifier, tenant.New(client, dyn, cfg), k8s.New(client, dyn, cfg), nil, nil, Options{Store: db})

	var gitToken atomic.Pointer[string]
	session, err := sdk.NewClient(&sdk.Implementation{Name: "test"}, nil).Connect(t.Context(),
		&sdk.StreamableClientTransport{Endpoint: "http://test/mcp", HTTPClient: &http.Client{
			Transport: remoteFixtureTransport{handler: handler, token: "alice-token", gitToken: &gitToken},
		}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()

	call := func(name string, args map[string]any) (string, bool) {
		t.Helper()
		result, err := session.CallTool(t.Context(), &sdk.CallToolParams{Name: name, Arguments: args})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		return result.Content[0].(*sdk.TextContent).Text, result.IsError
	}

	// get_artifact returns the created artifact with the non-nil arrays the schema requires.
	created, failed := call("create_artifact", map[string]any{"name": "birds", "type": "dataset"})
	if failed || !strings.Contains(created, `"name":"birds"`) {
		t.Fatalf("create_artifact = %s (error %v)", created, failed)
	}
	var made api.Artifact
	if err := json.Unmarshal([]byte(created), &made); err != nil || made.ID == "" {
		t.Fatalf("create_artifact text %q: %v", created, err)
	}
	got, failed := call("get_artifact", map[string]any{"id": made.ID})
	if failed || strings.Contains(got, `"versions":null`) || strings.Contains(got, `"tags":null`) {
		t.Fatalf("get_artifact = %s (error %v), want non-nil arrays", got, failed)
	}
	if !strings.Contains(got, `"tags":[]`) || !strings.Contains(got, `"versions":[`) {
		t.Fatalf("get_artifact = %s", got)
	}

	// update_artifact keeps the PATCH semantics without making tags required in the schema.
	if got, failed := call("update_artifact", map[string]any{"id": made.ID, "tags": []string{"songbirds"}}); failed || !strings.Contains(got, `"tags":["songbirds"]`) {
		t.Fatalf("update_artifact = %s (error %v)", got, failed)
	}
	patched, failed := call("update_artifact", map[string]any{"id": made.ID})
	if failed || strings.Contains(patched, `"tags":null`) || !strings.Contains(patched, `"tags":["songbirds"]`) {
		t.Fatalf("update_artifact omitted tags changed them: %s (error %v)", patched, failed)
	}

	// The reads under an empty group ledger answer with the empty arrays, not nulls, and carry
	// the rate card's currency like REST does.
	if got, failed := call("get_billing_ledger", map[string]any{"group": "lab"}); failed || !strings.Contains(got, `"entries":[]`) || !strings.Contains(got, `"total":0`) || !strings.Contains(got, `"currency":"USD"`) {
		t.Fatalf("get_billing_ledger = %s (error %v)", got, failed)
	}
	if got, failed := call("get_billing_usage", map[string]any{"group": "lab"}); failed || !strings.Contains(got, `"buckets":[]`) || !strings.Contains(got, `"currency":"USD"`) {
		t.Fatalf("get_billing_usage = %s (error %v)", got, failed)
	}

	// A ledger row comes back through the default call: the omitted limit reaches the store
	// as 50, not as the 0 that would answer an empty page on every group.
	if _, err := db.Credit(t.Context(), "lab", "topup", 5_000_000, "fixture", "alice", alice.ID); err != nil {
		t.Fatal(err)
	}
	ledger, failed := call("get_billing_ledger", map[string]any{"group": "lab"})
	if failed || !strings.Contains(ledger, `"total":1`) || !strings.Contains(ledger, `"amount_micros":5000000`) {
		t.Fatalf("get_billing_ledger with a row = %s (error %v)", ledger, failed)
	}
	if got, failed := call("get_billing_ledger", map[string]any{"group": "lab", "limit": 0, "offset": -1}); !failed || !strings.Contains(got, "INVALID_ARGUMENT") {
		t.Fatalf("get_billing_ledger with a negative offset = %s (error %v), want INVALID_ARGUMENT", got, failed)
	}

	// A job's training metrics read through the same core as REST: seeded points come back
	// keyed by tag and step, a small limit carries the next cursor, and an unknown uid is a
	// coded refusal.
	if err := db.RecordJob(t.Context(), api.JobRecord{UID: "train-1", TenantID: alice.ID, Group: "lab", Namespace: alice.Namespace,
		Name: "train", Kind: api.KindJob, Status: "Succeeded", Terminal: true, CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	batch := storage.MetricBatch{More: false}
	for step := int64(1); step <= 2; step++ {
		batch.Points = append(batch.Points, storage.TFScalar{Tag: "loss", Step: step, Value: 0.5, WallTime: float64(step)})
	}
	if _, err := db.SaveJobMetrics(t.Context(), "train-1", 0, batch, store.MetricComplete); err != nil {
		t.Fatal(err)
	}
	got, failed = call("get_job_training_metrics", map[string]any{"uid": "train-1"})
	if failed || !strings.Contains(got, `"tag":"loss"`) || !strings.Contains(got, `"step":1`) ||
		!strings.Contains(got, `"collection":"complete"`) || strings.Contains(got, `"points":null`) {
		t.Fatalf("get_job_training_metrics = %s (error %v)", got, failed)
	}
	if got, failed = call("get_job_training_metrics", map[string]any{"uid": "train-1", "limit": 1}); failed || !strings.Contains(got, `"next":"`) {
		t.Fatalf("get_job_training_metrics paged = %s (error %v), want a next cursor", got, failed)
	}
	// The generated cursor round-trips: the following page holds only the remaining point
	// and is the last one.
	var page struct {
		Next string `json:"next"`
	}
	if err := json.Unmarshal([]byte(got), &page); err != nil || page.Next == "" {
		t.Fatalf("paged text %q: %v", got, err)
	}
	got, failed = call("get_job_training_metrics", map[string]any{"uid": "train-1", "limit": 1, "after": page.Next})
	if failed || !strings.Contains(got, `"step":2`) || strings.Contains(got, `"step":1`) || strings.Contains(got, `"next":"`) {
		t.Fatalf("get_job_training_metrics after cursor = %s (error %v)", got, failed)
	}

	// A terminal job whose store status is complete answers from the persisted points with
	// no scan: refresh stays off, so the helper Job is not re-created. A forced refresh
	// would attempt a scan against the unavailable helper and report failed instead.
	if err := db.RecordJob(t.Context(), api.JobRecord{UID: "train-scan", TenantID: alice.ID, Group: "lab", Namespace: alice.Namespace,
		Name: "train", Kind: api.KindJob, Status: "Succeeded", Terminal: true, CreatedAt: time.Now(),
		RunDirectory: "runs/train/train-scan"}); err != nil {
		t.Fatal(err)
	}
	scanned := storage.MetricBatch{More: false, Points: []storage.TFScalar{{Tag: "loss", Step: 1, Value: 0.5, WallTime: 1}},
		Cursors: map[string]storage.MetricCursor{"k": {Offset: 1}}}
	if _, err := db.SaveJobMetrics(t.Context(), "train-scan", 0, scanned, store.MetricComplete); err != nil {
		t.Fatal(err)
	}
	got, failed = call("get_job_training_metrics", map[string]any{"uid": "train-scan"})
	if failed || !strings.Contains(got, `"collection":"complete"`) || !strings.Contains(got, `"step":1`) {
		t.Fatalf("get_job_training_metrics on a collected job = %s (error %v)", got, failed)
	}

	// Failures carry the API error codes.
	if got, failed := call("get_job_training_metrics", map[string]any{"uid": "ghost"}); !failed || !strings.Contains(got, "NOT_FOUND") {
		t.Fatalf("get_job_training_metrics ghost = %s (error %v), want NOT_FOUND", got, failed)
	}
	if got, failed := call("get_job_training_metrics", map[string]any{"uid": "../etc"}); !failed || !strings.Contains(got, "INVALID_ARGUMENT: invalid resource name") {
		t.Fatalf("get_job_training_metrics with a path uid = %s (error %v), want the coded refusal", got, failed)
	}
	if got, failed := call("get_devpod_metrics", map[string]any{"name": "../etc"}); !failed || !strings.Contains(got, "INVALID_ARGUMENT: invalid resource name") {
		t.Fatalf("get_devpod_metrics with a path name = %s (error %v), want the coded refusal", got, failed)
	}
	if got, failed := call("get_export", map[string]any{"id": "missing"}); !failed || !strings.Contains(got, "NOT_FOUND") {
		t.Fatalf("get_export = %s (error %v), want NOT_FOUND", got, failed)
	}
	if got, failed := call("retry_archive_recovery", map[string]any{"id": "missing", "version": 1}); !failed || !strings.Contains(got, "NOT_FOUND") {
		t.Fatalf("retry_archive_recovery = %s (error %v), want NOT_FOUND", got, failed)
	}
	if got, failed := call("save_job_artifact", map[string]any{"uid": "u1", "name": "birds", "type": "dataset", "idempotency_key": "bad key!"}); !failed || !strings.Contains(got, "INVALID_ARGUMENT") {
		t.Fatalf("save_job_artifact = %s (error %v), want INVALID_ARGUMENT", got, failed)
	}
	if got, failed := call("wait_for_devpod", map[string]any{"name": "ghost", "timeout_seconds": 1}); !failed || !strings.Contains(got, "NOT_FOUND") {
		t.Fatalf("wait_for_devpod = %s (error %v), want NOT_FOUND", got, failed)
	}
}
