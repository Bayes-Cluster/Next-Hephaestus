package store

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
)

func TestPostgresConcurrentGroupSettlement(t *testing.T) {
	if os.Getenv("HEPH_TEST_POSTGRES_DSN") == "" {
		t.Skip("requires PostgreSQL")
	}
	db := groupStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	if _, err := db.CreateGroup(ctx, api.CreateGroupRequest{DisplayName: "lab"}, "admin"); err != nil {
		t.Fatal(err)
	}
	// Hold the FK lock long enough for concurrent inserts to overlap.
	for _, stmt := range []string{
		`CREATE FUNCTION delay_order() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN PERFORM pg_sleep(0.25); RETURN NEW; END; $$`,
		`CREATE TRIGGER delay_order AFTER INSERT ON billing_orders FOR EACH ROW EXECUTE FUNCTION delay_order()`,
	} {
		if _, err := db.db.ExecContext(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}
	settle := func() {
		t.Helper()
		start := make(chan struct{})
		errs := make(chan error, 2)
		for _, id := range []string{"payment-1", "payment-2"} {
			go func() {
				<-start
				errs <- db.Settle(ctx, "fixture", id, "lab", 125)
			}()
		}
		close(start)
		for range 2 {
			if err := <-errs; err != nil {
				t.Error(err)
			}
		}
	}
	settle()
	settle()
	group, err := db.GroupByID(ctx, "lab")
	if err != nil || group.BalanceMicros != 250 {
		t.Fatalf("group = %+v, %v", group, err)
	}
	entries, total, err := db.Ledger(ctx, "lab", "", 10, 0)
	if err != nil || total != 2 || len(entries) != 2 || entries[0].ReferenceID == entries[1].ReferenceID {
		t.Fatalf("ledger = %+v, total = %d, err = %v", entries, total, err)
	}
}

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
	for _, group := range []string{"lab", "research"} {
		if _, err := s.CreateGroup(ctx, api.CreateGroupRequest{DisplayName: group}, "admin"); err != nil {
			t.Fatal(err)
		}
	}
	start := time.Date(2026, time.April, 1, 0, 0, 0, 0, time.UTC)
	const minuteCost int64 = 6_254_999_482_461
	buckets := make([]api.UsageBucket, 30*24*60)
	for i := range buckets {
		buckets[i] = api.UsageBucket{WorkloadUID: "training", BucketStart: start.Add(time.Duration(i) * time.Minute), CostMicros: minuteCost, VGPUFraction: 0.75}
	}
	if err := s.MeterBatch(ctx, tenant.ID, "lab", buckets, false); err != nil {
		t.Fatal(err)
	}
	if err := s.Meter(ctx, other.ID, "research", api.UsageBucket{WorkloadUID: "other", BucketStart: start, CostMicros: 99, VGPUFraction: 1}, false); err != nil {
		t.Fatal(err)
	}
	if err := s.Meter(ctx, tenant.ID, "lab", api.UsageBucket{WorkloadUID: "second", BucketStart: start, CostMicros: 7, VGPUFraction: 0.5}, false); err != nil {
		t.Fatal(err)
	}
	days, err := s.DailyUsage(ctx, "lab", "", start, start.AddDate(0, 1, 0))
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
	if days, err = s.DailyUsage(ctx, "research", "", start, start.AddDate(0, 1, 0)); err != nil || len(days) != 1 || days[0].CostMicros != 99 {
		t.Fatalf("research usage = %+v, %v", days, err)
	}
}

func TestGroupBillingIsolatesGroupsAndKeepsActors(t *testing.T) {
	ctx := t.Context()
	db := groupStore(t)
	platform := api.UserInfo{Username: "admin", Role: "admin", TenantID: "carol"}
	for _, g := range []string{"lab", "research"} {
		if _, err := db.CreateGroup(ctx, api.CreateGroupRequest{DisplayName: g}, "admin"); err != nil {
			t.Fatal(err)
		}
		if err := db.SetGroupMember(ctx, platform, g, "alice", "member"); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.SetGroupMember(ctx, platform, "lab", "bob", "member"); err != nil {
		t.Fatal(err)
	}
	for _, tenant := range []string{"alice", "bob"} {
		if err := db.SetDefaultGroup(ctx, tenant, "lab"); err != nil {
			t.Fatal(err)
		}
	}
	start := time.Date(2026, time.May, 1, 0, 0, 0, 0, time.UTC)
	charge := func(tenant, group, workload string, minute int, cost int64) {
		t.Helper()
		if err := db.Meter(ctx, tenant, group, api.UsageBucket{WorkloadUID: workload, BucketStart: start.Add(time.Duration(minute) * time.Minute), CostMicros: cost, VGPUFraction: 1}, true); err != nil {
			t.Fatal(err)
		}
	}
	credit := func(group, kind string, amount int64) {
		t.Helper()
		if _, err := db.Credit(ctx, group, kind, amount, "", "admin", "carol"); err != nil {
			t.Fatal(err)
		}
	}
	standing := func(group string) api.Group {
		t.Helper()
		g, err := db.GroupByID(ctx, group)
		if err != nil {
			t.Fatal(err)
		}
		return g
	}
	credit("lab", "topup", 1000)
	charge("alice", "lab", "alice-job", 0, 300)
	charge("bob", "lab", "bob-job", 0, 200)
	credit("research", "grant", 400)
	charge("alice", "research", "research-job", 0, 100)

	// Each group carries only its own balance, and every charge names the member behind it.
	if lab, research := standing("lab"), standing("research"); lab.BalanceMicros != 500 || research.BalanceMicros != 300 ||
		lab.BillingState != "normal" || research.BillingState != "normal" {
		t.Fatalf("lab = %+v, research = %+v", lab, research)
	}
	type entry struct{ Kind, Tenant, CreatedBy string }
	ledger := func(group string) (map[entry]bool, int, map[int64]bool) {
		t.Helper()
		entries, total, err := db.Ledger(ctx, group, "", 100, 0)
		if err != nil || len(entries) != total {
			t.Fatalf("%s ledger = %+v, %v", group, entries, err)
		}
		kinds, balances := map[entry]bool{}, map[int64]bool{}
		for _, e := range entries {
			if e.GroupID != group {
				t.Fatalf("%s ledger holds entry %+v", group, e)
			}
			kinds[entry{e.EntryType, e.TenantID, e.CreatedBy}] = true
			balances[e.BalanceAfterMicros] = true
		}
		return kinds, total, balances
	}
	labKinds, labTotal, labBalances := ledger("lab")
	researchKinds, researchTotal, _ := ledger("research")
	wantLab := map[entry]bool{{"topup", "carol", "admin"}: true, {"charge", "alice", "system"}: true, {"charge", "bob", "system"}: true}
	if wantResearch := map[entry]bool{{"grant", "carol", "admin"}: true, {"charge", "alice", "system"}: true}; labTotal != 3 || !reflect.DeepEqual(labKinds, wantLab) ||
		researchTotal != 2 || !reflect.DeepEqual(researchKinds, wantResearch) || !reflect.DeepEqual(labBalances, map[int64]bool{1000: true, 700: true, 500: true}) {
		t.Fatalf("lab ledger = %v %v, research ledger = %v", labKinds, labBalances, researchKinds)
	}
	usage := func(group string) map[string]string {
		t.Helper()
		buckets, err := db.Usage(ctx, group, "", start, start.Add(time.Minute))
		if err != nil {
			t.Fatal(err)
		}
		owners := map[string]string{}
		for _, b := range buckets {
			if b.GroupID != group {
				t.Fatalf("%s usage holds bucket %+v", group, b)
			}
			owners[b.WorkloadName+b.WorkloadUID] = b.TenantID
		}
		return owners
	}
	if lab, research := usage("lab"), usage("research"); !reflect.DeepEqual(lab, map[string]string{"alice-job": "alice", "bob-job": "bob"}) ||
		!reflect.DeepEqual(research, map[string]string{"research-job": "alice"}) {
		t.Fatalf("lab usage = %v, research usage = %v", lab, research)
	}
	breakdown, month, total, err := db.Spend(ctx, "lab", start)
	if err != nil || len(breakdown) != 1 || month != 500 || total != 500 {
		t.Fatalf("lab spend = %+v, %d, %d, %v", breakdown, month, total, err)
	}

	// A payment settles into one group exactly once and never crosses over to another.
	if err := db.Settle(ctx, "stripe", "pay-1", "lab", 250); err != nil {
		t.Fatal(err)
	}
	if err := db.Settle(ctx, "stripe", "pay-1", "lab", 250); err != nil {
		t.Fatal(err)
	}
	for _, settle := range []struct {
		provider, external, group string
		amount                    int64
		want                      error
	}{
		{"stripe", "pay-1", "lab", 999, ErrOrderConflict},
		{"stripe", "pay-1", "research", 250, ErrOrderConflict},
		{"stripe", "pay-1", "ghost", 250, sql.ErrNoRows},
	} {
		if err := db.Settle(ctx, settle.provider, settle.external, settle.group, settle.amount); !errors.Is(err, settle.want) {
			t.Fatalf("settle %s as %s = %v, want %v", settle.external, settle.group, err, settle.want)
		}
	}
	if lab, research := standing("lab"), standing("research"); lab.BalanceMicros != 750 || research.BalanceMicros != 300 {
		t.Fatalf("after payment lab = %+v, research = %+v", lab, research)
	}
	labKinds, labTotal, _ = ledger("lab")
	wantLab[entry{"topup", "", "stripe"}] = true
	if labTotal != 4 || !reflect.DeepEqual(labKinds, wantLab) {
		t.Fatalf("lab ledger after payment = %v", labKinds)
	}

	// Arrears is tracked per group and reaches the members of the group it concerns.
	charge("alice", "research", "research-job", 1, 400)
	if research := standing("research"); research.BalanceMicros != -100 || research.BillingState != "warning" || research.WarningSince == nil {
		t.Fatalf("research in arrears = %+v", research)
	}
	for range 2 {
		if suspended, err := db.AdvanceArrears(ctx, start.Add(2*time.Minute), time.Minute); err != nil || !reflect.DeepEqual(suspended, []string{"research"}) {
			t.Fatalf("suspended groups = %v, %v", suspended, err)
		}
	}
	if lab, research := standing("lab"), standing("research"); lab.BillingState != "normal" || research.BillingState != "suspended" {
		t.Fatalf("after grace lab = %+v, research = %+v", lab, research)
	}
	kinds := func(tenant string) []string {
		t.Helper()
		events, err := db.Events(ctx, tenant, 0, 10)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, event := range events {
			if event.ResourceName != "research" {
				t.Errorf("%s received event %+v about another group", tenant, event)
			}
			out = append(out, event.Kind)
		}
		return out
	}
	if got := kinds("alice"); !reflect.DeepEqual(got, []string{"billing.warning", "billing.suspended"}) {
		t.Fatalf("alice events = %v", got)
	}
	for _, tenant := range []string{"bob", "carol"} {
		if got := kinds(tenant); len(got) != 0 {
			t.Fatalf("%s received %v about a group outside its membership", tenant, got)
		}
	}
	credit("research", "topup", 100)
	if research := standing("research"); research.BillingState != "normal" || research.BalanceMicros != 0 {
		t.Fatalf("recovered research = %+v", research)
	}
	if got := kinds("alice"); !reflect.DeepEqual(got, []string{"billing.warning", "billing.suspended", "billing.recovered"}) {
		t.Fatalf("alice events = %v", got)
	}
	if suspended, err := db.AdvanceArrears(ctx, start.Add(3*time.Minute), time.Minute); err != nil || len(suspended) != 0 {
		t.Fatalf("suspended groups after recovery = %v, %v", suspended, err)
	}

	billings, err := db.GroupBillings(ctx, start)
	want := []api.GroupBilling{
		{ID: "lab", DisplayName: "lab", BillingState: "normal", BalanceMicros: 750, TopupMicros: 1250, MonthSpendMicros: 500, TotalSpendMicros: 500, GPUHours: 2.0 / 60},
		{ID: "research", DisplayName: "research", BillingState: "normal", TopupMicros: 500, MonthSpendMicros: 500, TotalSpendMicros: 500, GPUHours: 2.0 / 60},
	}
	if err != nil || !reflect.DeepEqual(billings, want) {
		t.Fatalf("group billings = %+v, %v", billings, err)
	}

	// A tenant only reaches the groups it belongs to.
	for _, tenant := range []string{"bob", "carol"} {
		if _, err := db.SelectGroup(ctx, tenant, "research"); !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("%s selected research: %v", tenant, err)
		}
	}
	selected, err := db.SelectGroup(ctx, "bob", "")
	if err != nil || selected.ID != "lab" || selected.BalanceMicros != 750 {
		t.Fatalf("bob default group = %+v, %v", selected, err)
	}
}

func TestConcurrentGroupCreditsKeepEveryUnit(t *testing.T) {
	db := groupStore(t)
	ctx := t.Context()
	if _, err := db.CreateGroup(ctx, api.CreateGroupRequest{DisplayName: "lab"}, "admin"); err != nil {
		t.Fatal(err)
	}
	const credits = 20
	var wg sync.WaitGroup
	failures := make(chan error, credits)
	for range credits {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := db.Credit(ctx, "lab", "topup", 1, "", "admin", "carol")
			if err != nil {
				failures <- err
			}
		}()
	}
	wg.Wait()
	close(failures)
	for err := range failures {
		t.Fatal(err)
	}
	group, err := db.GroupByID(ctx, "lab")
	if err != nil || group.BalanceMicros != credits {
		t.Fatalf("balance = %+v, %v; want %d", group, err, credits)
	}
	entries, total, err := db.Ledger(ctx, "lab", "", credits, 0)
	// A serialized ledger never repeats or skips a running balance.
	balances := map[int64]bool{}
	for _, e := range entries {
		balances[e.BalanceAfterMicros] = true
	}
	if err != nil || total != credits || len(balances) != credits {
		t.Fatalf("ledger holds %d entries with %d distinct running balances, err = %v", total, len(balances), err)
	}
}

func TestBillingMemberScope(t *testing.T) {
	ctx := t.Context()
	db := groupStore(t)
	if _, err := db.CreateGroup(ctx, api.CreateGroupRequest{DisplayName: "lab"}, "admin"); err != nil {
		t.Fatal(err)
	}
	for _, row := range []string{
		"INSERT INTO ledger_entries VALUES ('charge-alice','lab','alice','charge',-100,-100,'w1','','system',1)",
		"INSERT INTO ledger_entries VALUES ('charge-bob','lab','bob','charge',-40,-40,'w2','','system',2)",
		"INSERT INTO ledger_entries VALUES ('topup','lab',NULL,'topup',125,125,'pay-1','','fixture',3)",
		"INSERT INTO usage_buckets VALUES ('bucket-alice','alice','lab','u-alice','uid-a','devpod','a','cpu',1,100,100,0,0,100)",
		"INSERT INTO usage_buckets VALUES ('bucket-bob','bob','lab','u-bob','uid-b','devpod','b','cpu',1,100,100,0,0,40)",
	} {
		if _, err := db.db.ExecContext(ctx, row); err != nil {
			t.Fatal(err)
		}
	}
	// A plain member sees their own rows: the other member's charge and the group top-up,
	// which names no tenant, stay with the administrators.
	entries, total, err := db.Ledger(ctx, "lab", "alice", 10, 0)
	if err != nil || total != 1 || len(entries) != 1 || entries[0].TenantID != "alice" || entries[0].EntryType != "charge" {
		t.Fatalf("member ledger = %+v, %d, %v", entries, total, err)
	}
	if entries, total, err = db.Ledger(ctx, "lab", "", 10, 0); err != nil || total != 3 || len(entries) != 3 {
		t.Fatalf("full ledger = %+v, %d, %v", entries, total, err)
	}
	buckets, err := db.Usage(ctx, "lab", "alice", time.Unix(0, 0), time.Unix(2, 0))
	if err != nil || len(buckets) != 1 || buckets[0].TenantID != "alice" {
		t.Fatalf("member usage = %+v, %v", buckets, err)
	}
	// The daily aggregate obeys the same scope as the buckets it collapses.
	days, err := db.DailyUsage(ctx, "lab", "alice", time.Unix(0, 0), time.Unix(2, 0))
	if err != nil || len(days) != 1 || days[0].CostMicros != 100 {
		t.Fatalf("member daily usage = %+v, %v", days, err)
	}
	if days, err = db.DailyUsage(ctx, "lab", "", time.Unix(0, 0), time.Unix(2, 0)); err != nil || len(days) != 1 || days[0].CostMicros != 140 {
		t.Fatalf("group daily usage = %+v, %v", days, err)
	}
}
