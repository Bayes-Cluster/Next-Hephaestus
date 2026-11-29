package store

import (
	"testing"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
)

func TestRepeatedArrearsChecksEmitOnlyOnTransitions(t *testing.T) {
	ctx := t.Context()
	db, err := Open(ctx, "sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	u, err := db.UpsertIdentity(ctx, api.UserInfo{Issuer: "issuer", Subject: "user", Username: "alice"}, true, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Minute)
	for i := range 4 {
		b := api.UsageBucket{WorkloadUID: "pod", BucketStart: now.Add(time.Duration(i) * time.Minute), CostMicros: 10}
		if err := db.Meter(ctx, u.ID, b, true); err != nil {
			t.Fatal(err)
		}
		if err := db.Meter(ctx, u.ID, b, true); err != nil {
			t.Fatal(err)
		}
		if _, err := db.AdvanceArrears(ctx, b.BucketStart, time.Minute); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		if _, err := db.Credit(ctx, u.ID, "topup", 40, "", "admin"); err != nil {
			t.Fatal(err)
		}
	}
	events, err := db.Events(ctx, u.ID, 0, 10)
	if err != nil || len(events) != 3 {
		t.Fatalf("arrears events = %+v, %v", events, err)
	}
	for i, kind := range []string{"billing.warning", "billing.suspended", "billing.recovered"} {
		if events[i].Kind != kind {
			t.Fatalf("event %d = %s, want %s", i, events[i].Kind, kind)
		}
	}
}
