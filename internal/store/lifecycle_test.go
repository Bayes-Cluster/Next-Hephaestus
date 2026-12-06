package store

import (
	"testing"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
)

func TestCancelExport(t *testing.T) {
	ctx := t.Context()
	db := groupStore(t)
	now := time.Now()
	if err := db.AddExport(ctx, api.DataExport{ID: "export", TenantID: "alice", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	// A queued export cancels; a second cancel finds nothing to cancel.
	if canceled, err := db.CancelExport(ctx, "alice", "export"); err != nil || !canceled {
		t.Fatalf("cancel = %v, %v", canceled, err)
	}
	if canceled, err := db.CancelExport(ctx, "alice", "export"); err != nil || canceled {
		t.Fatalf("second cancel = %v, %v", canceled, err)
	}
	// A canceled export never returns to the queue, so retry stays refused.
	if retried, err := db.RetryExport(ctx, "alice", "export"); err != nil || retried {
		t.Fatalf("retry of a canceled export = %v, %v", retried, err)
	}
	// A running export cancels the same way.
	if err := db.AddExport(ctx, api.DataExport{ID: "running", TenantID: "alice", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ClaimExport(ctx, now.Add(time.Second), time.Minute); err != nil {
		t.Fatal(err)
	}
	if canceled, err := db.CancelExport(ctx, "alice", "running"); err != nil || !canceled {
		t.Fatalf("cancel running = %v, %v", canceled, err)
	}
	// The canceled status survives the worker's final write.
	v, err := db.Export(ctx, "alice", "running")
	if err != nil {
		t.Fatal(err)
	}
	v.Status = "succeeded"
	if updated, err := db.UpdateExport(ctx, v); err != nil || updated {
		t.Fatalf("final write over a canceled export = %v, %v", updated, err)
	}
}

func TestLastFlavorProtected(t *testing.T) {
	ctx := t.Context()
	db := groupStore(t)
	first := api.FlavorInfo{Name: "cpu-small", CPU: "2", Memory: "8Gi", SupportedKinds: []string{"devpod"}}
	if err := db.MutateFlavor(ctx, first, "create", "admin", api.RateCard{}); err != nil {
		t.Fatal(err)
	}
	second := first
	second.Name = "cpu-big"
	if err := db.MutateFlavor(ctx, second, "create", "admin", api.RateCard{}); err != nil {
		t.Fatal(err)
	}
	if err := db.MutateFlavor(ctx, first, "delete", "admin", api.RateCard{}); err != nil {
		t.Fatal(err)
	}
	if err := db.MutateFlavor(ctx, second, "delete", "admin", api.RateCard{}); err == nil {
		t.Fatal("the last flavor was deleted")
	}
}
