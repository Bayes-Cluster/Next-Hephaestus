package store

import (
	"errors"
	"testing"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
)

// The import states the API reads: a pause is recovery_paused through the same read the web
// uses, resuming puts it back into the importing set, an awaiting or paused import refuses
// deletion, and the upload cleanup never touches a paused import's object.
func TestArtifactImportStates(t *testing.T) {
	db := groupStore(t)
	ctx := t.Context()
	if _, err := db.CreateGroup(ctx, api.CreateGroupRequest{DisplayName: "research"}, "admin"); err != nil {
		t.Fatal(err)
	}
	if err := db.SetGroupMember(ctx, api.UserInfo{Role: "admin"}, "research", "alice", "member"); err != nil {
		t.Fatal(err)
	}
	_, v, err := db.CreateArtifact(ctx, "alice", "alice", "model", "states", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	u := ArtifactUpload{ID: "state-one", VersionID: v.ID, TenantID: "alice", Group: "lab", Size: 42, Expires: time.Now().Add(time.Hour).Unix()}
	if err := db.StartArtifactUpload(ctx, v.ArtifactID, u); err != nil {
		t.Fatal(err)
	}

	// Awaiting is visible through the API read and refuses deletion.
	got, err := db.PrivateArtifactVersion(ctx, "alice", v.ArtifactID, 1)
	if err != nil || got.Import == nil || got.Import.Status != "awaiting_upload" {
		t.Fatalf("awaiting read = %+v, %v", got.Import, err)
	}
	err = db.DeleteArtifact(ctx, "alice", v.ArtifactID, false)
	var conflict api.Error
	if !errors.As(err, &conflict) || conflict.Code != "CONFLICT" {
		t.Fatalf("deletion while awaiting = %v, want CONFLICT", err)
	}

	// Confirm moves to importing, the reconciler can pause it, and the API read follows.
	if err := db.ConfirmArtifactUpload(ctx, v.ArtifactID, u, `archive:{"upload":"state-one"}`); err != nil {
		t.Fatal(err)
	}
	imp, err := db.ArtifactImports(ctx)
	if err != nil || len(imp) != 1 || imp[0].ID != v.ID {
		t.Fatalf("importing set = %+v, %v", imp, err)
	}
	if err := db.BeginArchiveRecovery(ctx, imp[0], time.Now().Add(-time.Minute).Unix()); err != nil {
		t.Fatal(err)
	}
	// The pause takes the armed deadline as its CAS value, so re-read what Begin wrote.
	imp, err = db.ArtifactImports(ctx)
	if err != nil || len(imp) != 1 {
		t.Fatalf("armed importing set = %+v, %v", imp, err)
	}
	if err := db.PauseArchiveRecovery(ctx, imp[0]); err != nil {
		t.Fatal(err)
	}
	got, err = db.PrivateArtifactVersion(ctx, "alice", v.ArtifactID, 1)
	if err != nil || got.Import == nil || got.Import.Status != "recovery_paused" {
		t.Fatalf("paused read = %+v, %v", got.Import, err)
	}
	err = db.DeleteArtifact(ctx, "alice", v.ArtifactID, false)
	if !errors.As(err, &conflict) || conflict.Code != "CONFLICT" {
		t.Fatalf("deletion while paused = %v, want CONFLICT", err)
	}

	// The cleanup keeps the archive object of a paused import: even with the upload long
	// expired, the live import row spares it. A control upload with no live row is listed.
	_, control, err := db.CreateArtifact(ctx, "alice", "alice", "model", "control", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	controlUpload := ArtifactUpload{ID: "control-upload", VersionID: control.ID, TenantID: "alice", Group: "lab", Size: 1, Expires: time.Now().Add(-2 * time.Minute).Unix()}
	if err := db.StartArtifactUpload(ctx, control.ArtifactID, controlUpload); err != nil {
		t.Fatal(err)
	}
	// Push the paused import's upload past its expiry the same way a long pause would.
	if _, err := db.db.Exec(db.bind(`UPDATE artifact_uploads SET expires=? WHERE id=?`), time.Now().Add(-2*time.Minute).Unix(), u.ID); err != nil {
		t.Fatal(err)
	}
	uploads, err := db.ExpiredArtifactUploads(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(uploads) != 1 || uploads[0].ID != controlUpload.ID {
		t.Fatalf("cleanup list = %+v, want only the control upload", uploads)
	}

	// Resuming puts the import back into the driving set under its own group only.
	if err := db.ResumeArchiveRecovery(ctx, "alice", "other-group", v.ID); err == nil {
		t.Fatal("another group resumed recovery")
	}
	if err := db.ResumeArchiveRecovery(ctx, "alice", "lab", v.ID); err != nil {
		t.Fatal(err)
	}
	imp, err = db.ArtifactImports(ctx)
	if err != nil || len(imp) != 1 {
		t.Fatalf("resumed importing set = %+v, %v", imp, err)
	}
}
