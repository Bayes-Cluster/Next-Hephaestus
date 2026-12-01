package store

import (
	"testing"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
)

func TestEventWakeAndMeterBatch(t *testing.T) {
	ctx := t.Context()
	db, err := Open(ctx, "sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	u, err := db.UpsertIdentity(ctx, api.UserInfo{Issuer: "test", Subject: "alice", Username: "alice"}, true, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	wake, unsubscribe := db.SubscribeEvents(u.ID)
	defer unsubscribe()
	b := api.UsageBucket{WorkloadUID: "pod", BucketStart: time.Now(), CostMicros: 10, VGPUFraction: 0.5}
	if err := db.MeterBatch(ctx, u.ID, []api.UsageBucket{b, b}, true); err != nil {
		t.Fatal(err)
	}
	select {
	case <-wake:
	default:
		t.Fatal("missing committed billing event notification")
	}
	spend, err := db.TenantSpends(ctx, b.BucketStart)
	if err != nil || spend[u.ID].Total != 10 || spend[u.ID].Month != 10 || spend[u.ID].GPUHours != 0.5/60 {
		t.Fatalf("spend = %+v, err = %v", spend, err)
	}
}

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
