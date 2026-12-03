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

func (s server) billingSummary(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	out, err := s.doBillingSummary(r.Context(), u)
	return storageResult(w, http.StatusOK, out, err)
}

func (s server) doBillingSummary(ctx context.Context, u api.UserInfo) (api.BillingSummary, error) {
	breakdown, month, total, err := s.db.Spend(ctx, u.TenantID, monthStart(time.Now()))
	if err != nil {
		return *new(api.BillingSummary), err
	}
	t, err := s.db.Tenant(ctx, u.TenantID)
	if err != nil {
		return *new(api.BillingSummary), err
	}
	rates, err := s.activeRates(ctx)
	if err != nil {
		return *new(api.BillingSummary), err
	}
	return api.BillingSummary{Mode: s.billingMode(), Currency: rates.Currency, BillingState: t.BillingState,
		BalanceMicros: t.BalanceMicros, MonthSpendMicros: month, TotalSpendMicros: total, WarningSince: t.WarningSince, Breakdown: breakdown}, nil
}

func (s server) ledger(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	limit, offset, err := page(r)
	if err != nil {
		return err
	}
	entries, total, err := s.db.Ledger(r.Context(), u.TenantID, limit, offset)
	if err == nil {
		write(w, http.StatusOK, map[string]any{"entries": entries, "total": total})
	}
	return err
}

func csvWriter(w http.ResponseWriter, name string) *csv.Writer {
	w.Header().Set("Content-Type", "text/csv")
	w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
	return csv.NewWriter(w)
}

func (s server) billingUsage(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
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
		days, err := s.db.DailyUsage(r.Context(), u.TenantID, from, to)
		return storageResult(w, http.StatusOK, api.DailyBillingUsage{Daily: days}, err)
	}
	buckets, err := s.db.Usage(r.Context(), u.TenantID, from, to)
	if err != nil {
		return err
	}
	if format != "csv" {
		write(w, http.StatusOK, api.BillingUsage{Buckets: buckets})
		return nil
	}
	csv := csvWriter(w, "usage.csv")
	_ = csv.Write([]string{"id", "workload_uid", "workload_kind", "workload_name", "flavor", "bucket_start", "cpu_millis", "memory_mib", "vgpu_fraction", "cost_micros", "storage_gib"})
	for _, b := range buckets {
		_ = csv.Write([]string{b.ID, csvText(b.WorkloadUID), csvText(b.WorkloadKind), csvText(b.WorkloadName), csvText(b.Flavor), b.BucketStart.Format(time.RFC3339),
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
		TenantID   string `json:"tenant_id"`
		Amount     int64  `json:"amount_micros"`
	}
	if err := json.Unmarshal(body, &in); err != nil || in.ExternalID == "" || in.TenantID == "" || in.Amount <= 0 {
		return invalid("invalid payment order")
	}
	err = s.db.Settle(r.Context(), provider, in.ExternalID, in.TenantID, in.Amount)
	if errors.Is(err, store.ErrOrderConflict) {
		return denied("CONFLICT", err.Error())
	}
	if errors.Is(err, sql.ErrNoRows) {
		return denied("NOT_FOUND", "tenant not found")
	}
	if err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

type tenantSpend struct {
	TenantID     string  `json:"tenant_id"`
	Username     string  `json:"username"`
	Namespace    string  `json:"namespace"`
	BillingState string  `json:"billing_state"`
	Balance      int64   `json:"balance_micros"`
	Month        int64   `json:"month_spend_micros"`
	Total        int64   `json:"total_spend_micros"`
	GPUHours     float64 `json:"gpu_hours"`
}

func (s server) adminBilling(w http.ResponseWriter, r *http.Request, _ api.UserInfo, _ string) error {
	format := r.URL.Query().Get("format")
	if format != "" && format != "json" && format != "csv" {
		return invalid("format must be json or csv")
	}
	tenants, err := s.db.Tenants(r.Context())
	if err != nil {
		return err
	}
	results := make([]tenantSpend, 0, len(tenants))
	var month, total, balance int64
	spends, err := s.db.TenantSpends(r.Context(), monthStart(time.Now()))
	if err != nil {
		return err
	}
	for _, t := range tenants {
		spend := spends[t.ID]
		row := tenantSpend{TenantID: t.ID, Username: t.Username, Namespace: t.Namespace, BillingState: t.BillingState,
			Balance: t.BalanceMicros, Month: spend.Month, Total: spend.Total, GPUHours: spend.GPUHours}
		month += spend.Month
		total += spend.Total
		balance += t.BalanceMicros
		results = append(results, row)
	}
	if format == "csv" {
		csv := csvWriter(w, "billing-summary.csv")
		_ = csv.Write([]string{"tenant_id", "username", "namespace", "billing_state", "balance_micros", "month_spend_micros", "total_spend_micros", "gpu_hours"})
		for _, t := range results {
			_ = csv.Write([]string{t.TenantID, csvText(t.Username), csvText(t.Namespace), t.BillingState, strconv.FormatInt(t.Balance, 10), strconv.FormatInt(t.Month, 10),
				strconv.FormatInt(t.Total, 10), strconv.FormatFloat(t.GPUHours, 'f', -1, 64)})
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
		"total_balance_micros": balance, "rate_card": rateCard, "tenants": results})
	return nil
}

func (s server) credit(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	var in struct {
		TenantID string `json:"tenant_id"`
		Kind     string `json:"entry_type"`
		Amount   int64  `json:"amount_micros"`
		Note     string `json:"note"`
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
	e, err := s.db.Credit(r.Context(), in.TenantID, in.Kind, in.Amount, in.Note, u.Username)
	if errors.Is(err, sql.ErrNoRows) {
		return denied("NOT_FOUND", "tenant not found")
	}
	if err == nil {
		write(w, http.StatusCreated, e)
	}
	return err
}
