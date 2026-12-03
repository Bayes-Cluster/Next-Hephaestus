package store

import (
	"testing"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
)

func TestDailyUsageCollapsesMonthOfMinuteBuckets(t *testing.T) {
	ctx := t.Context()
	s, err := Open(ctx, "sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	tenant, err := s.UpsertIdentity(ctx, api.UserInfo{Issuer: "issuer", Subject: "alice", Username: "alice"}, true, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	other, err := s.UpsertIdentity(ctx, api.UserInfo{Issuer: "issuer", Subject: "bob", Username: "bob"}, true, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Date(2026, time.April, 1, 0, 0, 0, 0, time.UTC)
	const minuteCost int64 = 6_254_999_482_461
	buckets := make([]api.UsageBucket, 30*24*60)
	for i := range buckets {
		buckets[i] = api.UsageBucket{WorkloadUID: "training", BucketStart: start.Add(time.Duration(i) * time.Minute), CostMicros: minuteCost, VGPUFraction: 0.75}
	}
	if err := s.MeterBatch(ctx, tenant.ID, buckets, false); err != nil {
		t.Fatal(err)
	}
	if err := s.Meter(ctx, other.ID, api.UsageBucket{WorkloadUID: "other", BucketStart: start, CostMicros: 99, VGPUFraction: 1}, false); err != nil {
		t.Fatal(err)
	}
	if err := s.Meter(ctx, tenant.ID, api.UsageBucket{WorkloadUID: "second", BucketStart: start, CostMicros: 7, VGPUFraction: 0.5}, false); err != nil {
		t.Fatal(err)
	}
	days, err := s.DailyUsage(ctx, tenant.ID, start, start.AddDate(0, 1, 0))
	if err != nil || len(days) != 30 {
		t.Fatalf("daily usage returned %d points, err = %v", len(days), err)
	}
	for i, day := range days {
		cost, hours := 1440*minuteCost, 18.0
		if i == 0 {
			cost += 7
			hours = (1440*0.75 + 0.5) / 60
		}
		if !day.Day.Equal(start.AddDate(0, 0, i)) || day.CostMicros != cost || day.GPUHours != hours {
			t.Fatalf("day %d = %+v, want %d micros and %g GPU-hours", i, day, cost, hours)
		}
	}
}
