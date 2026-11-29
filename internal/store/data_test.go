package store

import (
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
)

func TestExportLeaseAndTenantIsolation(t *testing.T) {
	ctx := t.Context()
	db, err := Open(ctx, "sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	alice, err := db.UpsertIdentity(ctx, api.UserInfo{Issuer: "test", Subject: "1", Username: "alice"}, true, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	bob, err := db.UpsertIdentity(ctx, api.UserInfo{Issuer: "test", Subject: "2", Username: "bob"}, true, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	item := api.DataExport{ID: "export-1", TenantID: alice.ID, SourceType: "workspace", Destination: "s3://results", CreatedAt: now}
	if err := db.AddExport(ctx, item); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Export(ctx, bob.ID, item.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("cross-tenant export lookup: %v", err)
	}
	first, err := db.ClaimExport(ctx, now, time.Minute)
	if err != nil || first.Attempts != 1 || first.Status != "running" {
		t.Fatalf("first claim: %+v, %v", first, err)
	}
	if _, err := db.ClaimExport(ctx, now, time.Minute); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("leased export claim: %v", err)
	}
	second, err := db.ClaimExport(ctx, now.Add(2*time.Minute), time.Minute)
	if err != nil || second.Attempts != 2 || second.Status != "running" {
		t.Fatalf("stale claim: %+v, %v", second, err)
	}
	first.Status = "succeeded"
	if updated, err := db.UpdateExport(ctx, first); err != nil || updated {
		t.Fatalf("stale completion = %t, %v", updated, err)
	}
	second.Status = "failed"
	if updated, err := db.UpdateExport(ctx, second); err != nil || !updated {
		t.Fatalf("record failure = %t, %v", updated, err)
	}
	if retried, err := db.RetryExport(ctx, bob.ID, item.ID); err != nil || retried {
		t.Fatalf("cross-tenant retry = %t, %v", retried, err)
	}
	if retried, err := db.RetryExport(ctx, alice.ID, item.ID); err != nil || !retried {
		t.Fatalf("owner retry = %t, %v", retried, err)
	}
	third, err := db.ClaimExport(ctx, now, time.Minute)
	if err != nil || third.Attempts != 3 {
		t.Fatalf("retry claim: %+v, %v", third, err)
	}
}
