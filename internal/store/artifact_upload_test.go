package store

import (
	"database/sql"
	"errors"
	"testing"
	"time"
)

func TestArtifactUploadConfirmation(t *testing.T) {
	db := groupStore(t)
	ctx := t.Context()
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
	u.ID = "upload-two"
	if err := db.StartArtifactUpload(ctx, v.ArtifactID, u); err != nil {
		t.Fatal(err)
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
}
