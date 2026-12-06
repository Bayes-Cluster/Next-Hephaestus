package server

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/auth"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/k8s"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/store"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/tenant"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	"k8s.io/apimachinery/pkg/runtime"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
)

// The confirm endpoint's replay answers: two racing confirms both 202, a replay of a failed
// import its stored failure, and a replay of an upload whose import now belongs to another
// upload a conflict instead of a 202 naming the old Job.
func TestArtifactUploadConfirmReplay(t *testing.T) {
	ctx := t.Context()
	cfg, err := config.Load("../../configs/server.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	cfg.StoragePool.SharedStorageClass = "shared"
	cfg.Auth.DevStaticTokens = map[string]string{"alice-token": "alice"}
	verifier, err := auth.NewStaticVerifier(cfg.Auth)
	if err != nil {
		t.Fatal(err)
	}
	db := phase4Store(t)
	alice := joinGroup(t, db, "alice", "lab")
	client := fake.NewSimpleClientset()
	dyn := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme())
	// The confirm endpoint requires object storage to be wired: the handler's own first
	// confirm stats the uploaded object through it, and the replay path skips the stat. The
	// stub answers the stat with the size the upload declared and a non-empty ETag.
	s3Stub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", `"stub-etag"`)
		w.Header().Set("Content-Length", "8")
		w.Header().Set("Last-Modified", time.Now().UTC().Format(http.TimeFormat))
		w.WriteHeader(http.StatusOK)
	}))
	defer s3Stub.Close()
	services := k8s.New(client, dyn, cfg)
	cfg.ObjectStorage = config.ObjectStorage{Enabled: true, Endpoint: s3Stub.URL, PublicEndpoint: s3Stub.URL, Bucket: "hephaestus", AccessKey: "test", SecretKey: "test"}
	if err := services.Transfers.ConfigureData(db); err != nil {
		t.Fatal(err)
	}
	handler := New(cfg, verifier, tenant.New(client, dyn, cfg), services, nil, nil, Options{Store: db})

	start := func(t *testing.T, name string) (api.ArtifactVersion, store.ArtifactUpload) {
		t.Helper()
		_, v, err := db.CreateArtifact(ctx, alice.ID, alice.ID, "model", name, "", nil)
		if err != nil {
			t.Fatal(err)
		}
		u := store.ArtifactUpload{ID: "upload-" + name, VersionID: v.ID, TenantID: alice.ID, Group: "lab", Size: 8, Expires: time.Now().Add(time.Hour).Unix()}
		if err := db.StartArtifactUpload(ctx, v.ArtifactID, u); err != nil {
			t.Fatal(err)
		}
		return v, u
	}

	// Two confirms of the same upload both answer 202: the first is the handler's own — it
	// stats the object through the storage client, moves the row to importing and marks the
	// upload confirmed — and the replay re-reads it as its own confirm.
	v, race := start(t, "race")
	for range 2 {
		r := httptest.NewRequest("POST", "/api/v1/artifacts/"+v.ArtifactID+"/uploads/"+race.ID, nil)
		r.Header.Set("Authorization", "Bearer alice-token")
		checkRequest(t, handler, r, http.StatusAccepted, "")
	}

	// A replay of a confirmed upload whose import failed answers the stored failure, not a
	// generic upload-expired.
	if err := db.FinishArtifactImport(ctx, v.ID, false, "invalid archive", 0); err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("POST", "/api/v1/artifacts/"+v.ArtifactID+"/uploads/"+race.ID, nil)
	r.Header.Set("Authorization", "Bearer alice-token")
	checkRequest(t, handler, r, http.StatusGone, "Import failed (invalid archive)")

	// Upload B supersedes the failed import; the replay — still marked confirmed — reads B's
	// key and answers a conflict instead of a 202 naming the old import Job.
	second := store.ArtifactUpload{ID: "upload-b", VersionID: v.ID, TenantID: alice.ID, Group: "lab", Size: 9, Expires: time.Now().Add(time.Hour).Unix()}
	if err := db.StartArtifactUpload(ctx, v.ArtifactID, second); err != nil {
		t.Fatal(err)
	}
	if err := db.ConfirmArtifactUpload(ctx, v.ArtifactID, second, "archive:new"); err != nil {
		t.Fatal(err)
	}
	r = httptest.NewRequest("POST", "/api/v1/artifacts/"+v.ArtifactID+"/uploads/"+race.ID, nil)
	r.Header.Set("Authorization", "Bearer alice-token")
	checkRequest(t, handler, r, http.StatusConflict, "superseded")
}
