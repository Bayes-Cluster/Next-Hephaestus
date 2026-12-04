package store

import (
	"testing"

	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
)

func TestArtifactPublicationPolicy(t *testing.T) {
	ctx := t.Context()
	db, err := Open(ctx, "sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	owner, err := db.UpsertIdentity(ctx, api.UserInfo{Issuer: "test", Subject: "alice", Username: "alice"}, true, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	a, _, err := db.CreateArtifact(ctx, owner.ID, "alice", "dataset", "training")
	if err != nil {
		t.Fatal(err)
	}
	for version, expected := range []string{"rejected", "copying", "copying"} {
		n := version + 1
		if n > 1 {
			if _, err := db.AddArtifactVersion(ctx, owner.ID, a.ID); err != nil {
				t.Fatal(err)
			}
		}
		if n == 3 {
			if err := db.SetPublicApproval(ctx, false, "admin"); err != nil {
				t.Fatal(err)
			}
		}
		v, err := db.RequestPublication(ctx, "another-admin", a.ID, n, true, true)
		if err != nil {
			t.Fatal(err)
		}
		if n < 3 {
			if v.Status != "pending_approval" {
				t.Fatalf("default status = %s", v.Status)
			}
			v, err = db.DecidePublication(ctx, v.ID, "admin", n == 2)
			if err != nil {
				t.Fatal(err)
			}
		}
		if v.Status != expected {
			t.Fatalf("v%d status = %s, want %s", n, v.Status, expected)
		}
	}
	copies, err := db.ArtifactCopies(ctx, "copying")
	if err != nil || len(copies) != 2 {
		t.Fatalf("copy queue: %v, %v", copies, err)
	}
	copy := copies[0]
	if err := db.FinishArtifactCopy(ctx, copy.ID, copy.Attempt, false); err != nil {
		t.Fatal(err)
	}
	if _, err := db.RequestPublication(ctx, owner.ID, a.ID, copy.Version, true, false); err != nil {
		t.Fatal(err)
	}
	if err := db.FinishArtifactCopy(ctx, copy.ID, copy.Attempt, true); err != nil {
		t.Fatal(err)
	}
	copies, err = db.ArtifactCopies(ctx, "copying")
	if err != nil || len(copies) != 2 || copies[0].Attempt != copy.Attempt+1 {
		t.Fatalf("retry queue: %v, %v", copies, err)
	}
}
