package store

import (
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
)

func TestArtifactUploadConfirmation(t *testing.T) {
	db := groupStore(t)
	ctx := t.Context()
	if _, err := db.CreateGroup(ctx, api.CreateGroupRequest{DisplayName: "research"}, "admin"); err != nil {
		t.Fatal(err)
	}
	if err := db.SetGroupMember(ctx, api.UserInfo{Role: "admin"}, "research", "alice", "member"); err != nil {
		t.Fatal(err)
	}
	_, v, err := db.CreateArtifact(ctx, "alice", "alice", "model", "upload", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	u := ArtifactUpload{ID: "upload-one", VersionID: v.ID, TenantID: "alice", Group: "lab", Size: 42, Expires: time.Now().Add(time.Minute).Unix()}
	if err := db.StartArtifactUpload(ctx, v.ArtifactID, u); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ArtifactUpload(ctx, u.ID, "bob", v.ArtifactID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("cross-tenant lookup: %v", err)
	}
	// The confirm is idempotent: the replay of the same upload is the same confirm.
	for range 2 {
		if err := db.ConfirmArtifactUpload(ctx, v.ArtifactID, u, "archive:example"); err != nil {
			t.Fatal(err)
		}
	}
	imports, err := db.ArtifactImports(ctx)
	if err != nil || len(imports) != 1 || imports[0].CreatedAt.Before(time.Now().Add(-time.Minute)) {
		t.Fatalf("missing confirmation timestamp: %+v, %v", imports, err)
	}
	if err := db.FinishArtifactImport(ctx, v.ID, false, "invalid archive", 0); err != nil {
		t.Fatal(err)
	}
	// A replay of a confirmed upload whose import failed is not a success.
	if err := db.ConfirmArtifactUpload(ctx, v.ArtifactID, u, "archive:example"); err == nil {
		t.Fatal("replaying a failed import confirmed it again")
	}
	u.ID = "upload-two"
	if err := db.StartArtifactUpload(ctx, v.ArtifactID, u); err != nil {
		t.Fatal(err)
	}
	// Upload A's confirm arriving after B superseded the row is a conflict, not a 202.
	if err := db.ConfirmArtifactUpload(ctx, v.ArtifactID, ArtifactUpload{ID: "upload-one", VersionID: v.ID, TenantID: "alice"}, "archive:stale"); err == nil {
		t.Fatal("superseded upload confirmed")
	}
	if err := db.ConfirmArtifactUpload(ctx, v.ArtifactID, u, "archive:retry"); err != nil {
		t.Fatal(err)
	}
	if err := db.FinishArtifactImport(ctx, v.ID, true, "", 0); err != nil {
		t.Fatal(err)
	}
	got, err := db.PrivateArtifactVersion(ctx, "alice", v.ArtifactID, 1)
	if err != nil || got.Import == nil || got.Import.Status != "imported" {
		t.Fatalf("version = %+v, err = %v", got, err)
	}
	// A superseding upload takes the version over from an awaiting one, which is what cancel
	// means on the server — and the retrying group takes the import with it, or the Job would
	// be created and billed under the group of the upload it replaces.
	_, v2, err := db.CreateArtifact(ctx, "alice", "alice", "model", "supersede", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	first := ArtifactUpload{ID: "abandon-me", VersionID: v2.ID, TenantID: "alice", Group: "lab", Size: 7, Expires: time.Now().Add(time.Hour).Unix()}
	if err := db.StartArtifactUpload(ctx, v2.ArtifactID, first); err != nil {
		t.Fatal(err)
	}
	second := ArtifactUpload{ID: "take-over", VersionID: v2.ID, TenantID: "alice", Group: "research", Size: 9, Expires: time.Now().Add(time.Hour).Unix()}
	if err := db.StartArtifactUpload(ctx, v2.ArtifactID, second); err != nil {
		t.Fatal(err)
	}
	if phase, key, _, err := db.ImportState(ctx, v2.ID); err != nil || phase != "awaiting_upload" || key != "upload:take-over" {
		t.Fatalf("phase = %q, key = %q, %v", phase, key, err)
	}
	if err := db.ConfirmArtifactUpload(ctx, v2.ArtifactID, second, "archive:new"); err != nil {
		t.Fatal(err)
	}
	// The row carries B's key in a live phase, so a handler replaying A's confirm reads the
	// mismatch and answers CONFLICT instead of a 202 naming A's import Job.
	phase, key, _, err := db.ImportState(ctx, v2.ID)
	if err != nil || phase != "importing" || key != "upload:take-over" {
		t.Fatalf("state after B = %q/%q, %v", phase, key, err)
	}
	imports, listErr := db.ArtifactImports(ctx)
	if listErr != nil || len(imports) != 1 || imports[0].Group != "research" {
		t.Fatalf("import group = %+v, %v, want research", imports, listErr)
	}
}
