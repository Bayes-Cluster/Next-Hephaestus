package server

import (
	"errors"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
)

func exportErrorCode(err error) string {
	var detail api.Error
	errors.As(err, &detail)
	return detail.Code
}

// Cancel distinguishes a missing export (404) from a finished one (409), including one that
// finishes between the read and the update.
func TestCancelExportStatus(t *testing.T) {
	ctx := t.Context()
	db := phase4Store(t)
	alice, err := db.UpsertIdentity(ctx, api.UserInfo{Issuer: "heph:dev-static", Subject: "alice", Username: "alice"}, true, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	add := func(id string) {
		t.Helper()
		if err := db.AddExport(ctx, api.DataExport{ID: id, TenantID: alice.ID, SourceType: "workspace", SourceName: "w",
			Destination: "s3://bucket/prefix", CreatedAt: now, UpdatedAt: now}); err != nil {
			t.Fatal(err)
		}
	}
	// "succeeded" and "failed" reach their terminal status through a claim, the way the
	// export worker moves them; "canceled" goes through cancel.
	for _, id := range []string{"succeeded", "failed"} {
		add(id)
		if _, err := db.ClaimExport(ctx, now.Add(time.Second), time.Minute); err != nil {
			t.Fatal(err)
		}
		v, err := db.Export(ctx, alice.ID, id)
		if err != nil {
			t.Fatal(err)
		}
		v.Status = id
		if updated, err := db.UpdateExport(ctx, v); err != nil || !updated {
			t.Fatalf("finish %s = %v, %v", id, updated, err)
		}
	}
	add("canceled")
	if _, err := db.CancelExport(ctx, alice.ID, "canceled"); err != nil {
		t.Fatal(err)
	}
	add("queued")

	s := server{db: db}
	u := api.UserInfo{TenantID: alice.ID}
	call := func(id string) error {
		r := httptest.NewRequest("POST", "/api/v1/exports/"+id+"/cancel", nil)
		r.SetPathValue("id", id)
		return s.cancelExport(httptest.NewRecorder(), r, u, "")
	}
	// An unknown id answers 404.
	if err := call("missing"); exportErrorCode(err) != "NOT_FOUND" {
		t.Fatalf("cancel missing = %v, want NOT_FOUND", err)
	}
	// A finished export answers 409 whatever its terminal status.
	for _, id := range []string{"succeeded", "failed", "canceled"} {
		if err := call(id); exportErrorCode(err) != "CONFLICT" {
			t.Fatalf("cancel %s = %v, want CONFLICT", id, err)
		}
	}
	// A queued export cancels, and a second cancel sees it finished.
	if err := call("queued"); err != nil {
		t.Fatalf("cancel queued = %v", err)
	}
	if err := call("queued"); exportErrorCode(err) != "CONFLICT" {
		t.Fatalf("second cancel = %v, want CONFLICT", err)
	}
	// The race branch: the caller's read saw the export active, but the update matched
	// nothing because it finished in between — still a conflict, never a miss.
	stale := api.DataExport{ID: "failed", TenantID: alice.ID, Status: "running"}
	if err := s.doCancelExport(ctx, u, stale); exportErrorCode(err) != "CONFLICT" {
		t.Fatalf("cancel after a stale active read = %v, want CONFLICT", err)
	}
}
