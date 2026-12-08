package server

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/store"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
)

func monthStart(t time.Time) time.Time {
	t = t.UTC()
	return time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, time.UTC)
}

func (s server) currency() string {
	if s.cfg.Billing.Currency == "" {
		return "USD"
	}
	return s.cfg.Billing.Currency
}

// billingGroupRequest resolves the group a billing read names. A platform admin may address
// any group: these reads are the only cross-group surface, and membership stays required
// everywhere writes flow.
func (s server) billingGroupRequest(r *http.Request, u api.UserInfo) (context.Context, error) {
	ctx, err := s.groupRequest(r, u)
	if err == nil || u.Role != "admin" {
		return ctx, err
	}
	g, gerr := s.db.GroupByID(r.Context(), r.URL.Query().Get("group"))
	if gerr != nil {
		return ctx, err
	}
	return config.WithGroup(ctx, g), nil
}

func (s server) billingSummary(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	ctx, err := s.billingGroupRequest(r, u)
	if err != nil {
		return err
	}
	out, err := s.doBillingSummary(ctx)
	return storageResult(w, http.StatusOK, out, err)
}

func (s server) doBillingSummary(ctx context.Context) (api.BillingSummary, error) {
	g := config.Group(ctx)
	breakdown, month, total, err := s.db.Spend(ctx, g.ID, monthStart(time.Now()))
	if err != nil {
		return *new(api.BillingSummary), err
	}
	rates, err := s.activeRates(ctx)
	if err != nil {
		return *new(api.BillingSummary), err
	}
	return api.BillingSummary{GroupID: g.ID, DisplayName: g.DisplayName, Mode: s.billingMode(), Currency: rates.Currency, BillingState: g.BillingState,
		BalanceMicros: g.BalanceMicros, MonthSpendMicros: month, TotalSpendMicros: total, WarningSince: g.WarningSince, Breakdown: breakdown}, nil
}

// billingMemberScope resolves whose rows the caller sees: everyone for a platform or group
// administrator, their own for a plain member. The store hides group-level top-up rows from a
// member along with the other tenants.
func (s server) billingMemberScope(ctx context.Context, u api.UserInfo) (string, error) {
	if u.Role == "admin" {
		return "", nil
	}
	role, err := s.db.GroupRole(ctx, u.TenantID, config.Group(ctx).ID)
	if errors.Is(err, sql.ErrNoRows) {
		// withGroup already proved membership; treat the impossible as a member scope.
		return u.TenantID, nil
	}
	if err != nil {
		return "", err
	}
	if role == "admin" {
		return "", nil
	}
	return u.TenantID, nil
}

func (s server) ledger(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	limit, offset, err := page(r)
	if err != nil {
		return err
	}
	ctx, err := s.billingGroupRequest(r, u)
	if err != nil {
		return err
	}
	member, err := s.billingMemberScope(ctx, u)
	if err != nil {
		return err
	}
	entries, total, err := s.db.Ledger(ctx, config.Group(ctx).ID, member, limit, offset)
	if err == nil {
		rates, ratesErr := s.activeRates(ctx)
		if ratesErr != nil {
			return ratesErr
		}
		if entries == nil {
			entries = []api.LedgerEntry{}
		}
		write(w, http.StatusOK, api.BillingLedger{Entries: entries, Total: total, Currency: rates.Currency})
	}
	return err
}

func csvWriter(w http.ResponseWriter, name string) *csv.Writer {
	w.Header().Set("Content-Type", "text/csv")
	w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
	return csv.NewWriter(w)
}

var usageColumns = []string{"id", "tenant_id", "workload_uid", "workload_kind", "workload_name", "flavor", "bucket_start", "cpu_millis", "memory_mib", "vgpu_fraction", "cost_micros", "storage_gib"}

func (s server) billingUsage(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	ctx, err := s.billingGroupRequest(r, u)
	if err != nil {
		return err
	}
	group := config.Group(ctx).ID
	member, err := s.billingMemberScope(ctx, u)
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	from, to := monthStart(now), now
	q := r.URL.Query()
	for _, v := range []struct {
		name string
		dest *time.Time
	}{{"from", &from}, {"to", &to}} {
		if raw := q.Get(v.name); raw != "" {
			t, err := time.Parse(time.RFC3339, raw)
			if err != nil {
				return invalid(v.name + " must use RFC3339")
			}
			*v.dest = t
		}
	}
	if !from.Before(to) {
		return invalid("from must precede to")
	}
	format := q.Get("format")
	if format != "" && format != "json" && format != "csv" {
		return invalid("format must be json or csv")
	}
	if aggregate := q.Get("aggregate"); format != "csv" && aggregate != "" {
		if aggregate != "daily" {
			return invalid("aggregate must be daily")
		}
		days, err := s.db.DailyUsage(ctx, group, member, from, to)
		return storageResult(w, http.StatusOK, api.DailyBillingUsage{Daily: days}, err)
	}
	buckets, err := s.db.Usage(ctx, group, member, from, to)
	if err != nil {
		return err
	}
	if format != "csv" {
		rates, err := s.activeRates(ctx)
		if err != nil {
			return err
		}
		if buckets == nil {
			buckets = []api.UsageBucket{}
		}
		write(w, http.StatusOK, api.BillingUsage{Buckets: buckets, Currency: rates.Currency})
		return nil
	}
	csv := csvWriter(w, "usage.csv")
	_ = csv.Write(usageColumns)
	for _, b := range buckets {
		_ = csv.Write([]string{b.ID, b.TenantID, csvText(b.WorkloadUID), csvText(b.WorkloadKind), csvText(b.WorkloadName), csvText(b.Flavor), b.BucketStart.Format(time.RFC3339),
			strconv.FormatInt(b.CPUMillis, 10), strconv.FormatInt(b.MemoryMiB, 10), strconv.FormatFloat(b.VGPUFraction, 'f', -1, 64), strconv.FormatInt(b.CostMicros, 10), strconv.FormatFloat(b.StorageGiB, 'f', -1, 64)})
	}
	csv.Flush()
	return nil
}

func (s server) webhook(w http.ResponseWriter, r *http.Request) error {
	provider := r.PathValue("provider")
	secret := s.cfg.Billing.WebhookSecrets[provider]
	if secret == "" {
		return denied("NOT_FOUND", "payment provider is not configured")
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 64<<10))
	if err != nil {
		return invalid("invalid webhook body")
	}
	signature, err := hex.DecodeString(strings.TrimPrefix(r.Header.Get("X-Heph-Signature"), "sha256="))
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	if err != nil || !hmac.Equal(signature, mac.Sum(nil)) {
		return denied("UNAUTHENTICATED", "invalid webhook signature")
	}
	var in struct {
		ExternalID string `json:"external_id"`
		GroupID    string `json:"group_id"`
		Amount     int64  `json:"amount_micros"`
	}
	if err := json.Unmarshal(body, &in); err != nil || in.ExternalID == "" || in.GroupID == "" || in.Amount <= 0 {
		return invalid("invalid payment order")
	}
	err = s.db.Settle(r.Context(), provider, in.ExternalID, in.GroupID, in.Amount)
	if errors.Is(err, store.ErrOrderConflict) {
		return denied("CONFLICT", err.Error())
	}
	if errors.Is(err, sql.ErrNoRows) {
		return denied("NOT_FOUND", "group not found")
	}
	if err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (s server) adminBilling(w http.ResponseWriter, r *http.Request, _ api.UserInfo, _ string) error {
	format := r.URL.Query().Get("format")
	if format != "" && format != "json" && format != "csv" {
		return invalid("format must be json or csv")
	}
	groups, err := s.db.GroupBillings(r.Context(), monthStart(time.Now()))
	if err != nil {
		return err
	}
	var month, total, balance, topup int64
	for _, g := range groups {
		month, total, balance, topup = month+g.MonthSpendMicros, total+g.TotalSpendMicros, balance+g.BalanceMicros, topup+g.TopupMicros
	}
	if format == "csv" {
		csv := csvWriter(w, "billing-summary.csv")
		_ = csv.Write([]string{"group_id", "billing_state", "balance_micros", "topup_micros", "month_spend_micros", "total_spend_micros", "gpu_hours"})
		for _, g := range groups {
			_ = csv.Write([]string{g.ID, g.BillingState, strconv.FormatInt(g.BalanceMicros, 10), strconv.FormatInt(g.TopupMicros, 10),
				strconv.FormatInt(g.MonthSpendMicros, 10), strconv.FormatInt(g.TotalSpendMicros, 10), strconv.FormatFloat(g.GPUHours, 'f', -1, 64)})
		}
		csv.Flush()
		return nil
	}
	type flavorRate struct {
		Flavor string `json:"flavor"`
		Hourly int64  `json:"hourly_rate_micros"`
	}
	active, err := s.activeRates(r.Context())
	if err != nil {
		return err
	}
	rateCard := struct {
		api.UnitRates
		Version     int64        `json:"version"`
		FlavorRates []flavorRate `json:"flavor_rates"`
	}{UnitRates: active.UnitRates, Version: active.Version, FlavorRates: []flavorRate{}}
	for name, hourly := range active.FlavorRates {
		if hourly != nil {
			rateCard.FlavorRates = append(rateCard.FlavorRates, flavorRate{name, *hourly})
		}
	}
	slices.SortFunc(rateCard.FlavorRates, func(a, b flavorRate) int { return strings.Compare(a.Flavor, b.Flavor) })
	write(w, http.StatusOK, map[string]any{"mode": s.billingMode(), "currency": active.Currency, "total_spend_micros": total, "month_spend_micros": month,
		"total_balance_micros": balance, "total_topup_micros": topup, "rate_card": rateCard, "groups": groups})
	return nil
}

func (s server) credit(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	var in struct {
		GroupID string `json:"group_id"`
		Kind    string `json:"entry_type"`
		Amount  int64  `json:"amount_micros"`
		Note    string `json:"note"`
	}
	if err := readRequest(w, r, 64<<10, &in); err != nil {
		return err
	}
	switch in.Kind {
	case "topup", "grant", "refund":
		if in.Amount <= 0 {
			return invalid("credit amount must be positive")
		}
	case "adjustment":
		if in.Amount == 0 {
			return invalid("adjustment amount must be nonzero")
		}
	default:
		return invalid("invalid ledger entry type")
	}
	e, err := s.db.Credit(r.Context(), in.GroupID, in.Kind, in.Amount, in.Note, u.Username, u.TenantID)
	if errors.Is(err, sql.ErrNoRows) {
		return denied("NOT_FOUND", "group not found")
	}
	if err == nil {
		write(w, http.StatusCreated, e)
	}
	return err
}
