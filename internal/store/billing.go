package store

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	"github.com/google/uuid"
)

var ErrOrderConflict = errors.New("payment does not match existing order")

func (s *Store) appendCredit(ctx context.Context, tx *sql.Tx, id, kind string, amount int64, ref, note, actor string, when time.Time) (api.LedgerEntry, error) {
	e := api.LedgerEntry{ID: uuid.NewString(), TenantID: id, EntryType: kind, AmountMicros: amount, ReferenceID: ref, Note: note, CreatedBy: actor, CreatedAt: when.UTC().Truncate(time.Second)}
	var balance int64
	var state string
	var warning sql.NullInt64
	query := "SELECT balance_micros,billing_state,warning_since FROM tenants WHERE id=?"
	if s.postgres {
		query += " FOR UPDATE"
	}
	if err := tx.QueryRowContext(ctx, s.bind(query), id).Scan(&balance, &state, &warning); err != nil {
		return e, err
	}
	if (amount > 0 && balance > math.MaxInt64-amount) || (amount < 0 && balance < math.MinInt64-amount) {
		return e, errors.New("balance would overflow")
	}
	e.BalanceAfterMicros = balance + amount
	previous := state
	if e.BalanceAfterMicros >= 0 {
		state, warning = "normal", sql.NullInt64{}
	} else if state == "normal" {
		state, warning = "warning", sql.NullInt64{Int64: e.CreatedAt.Unix(), Valid: true}
	}
	if _, err := tx.ExecContext(ctx, s.bind("UPDATE tenants SET balance_micros=?,billing_state=?,warning_since=? WHERE id=?"), e.BalanceAfterMicros, state, warning, id); err != nil {
		return e, err
	}
	_, err := tx.ExecContext(ctx, s.bind("INSERT INTO ledger_entries (id,tenant_id,entry_type,amount_micros,balance_after_micros,reference_id,note,created_by,created_at) VALUES (?,?,?,?,?,?,?,?,?)"), e.ID, id, kind, amount, e.BalanceAfterMicros, ref, note, actor, e.CreatedAt.Unix())
	if err == nil && state != previous {
		err = s.billingTransition(ctx, tx, id, state, e.ID, when)
	}
	return e, err
}

func (s *Store) Credit(ctx context.Context, id, kind string, amount int64, note, actor string) (e api.LedgerEntry, err error) {
	err = s.transaction(ctx, func(tx *sql.Tx) error {
		e, err = s.appendCredit(ctx, tx, id, kind, amount, "", note, actor, time.Now())
		if err != nil {
			return err
		}
		return s.audit(ctx, tx, actor, "billing."+kind, id, e.ID)
	})
	return
}

func (s *Store) Meter(ctx context.Context, id string, b api.UsageBucket, prepaid bool) error {
	return s.MeterBatch(ctx, id, []api.UsageBucket{b}, prepaid)
}

func (s *Store) MeterBatch(ctx context.Context, id string, buckets []api.UsageBucket, prepaid bool) error {
	return s.transaction(ctx, func(tx *sql.Tx) error {
		if s.postgres && prepaid {
			// Serialize prepaid batches before they can acquire usage-key locks.
			var locked string
			err := tx.QueryRowContext(ctx, "SELECT id FROM tenants WHERE id=$1 FOR UPDATE", id).Scan(&locked)
			if errors.Is(err, sql.ErrNoRows) {
				return nil
			}
			if err != nil {
				return err
			}
		}
		for _, b := range buckets {
			if err := s.meter(ctx, tx, id, b, prepaid); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *Store) meter(ctx context.Context, tx *sql.Tx, id string, b api.UsageBucket, prepaid bool) error {
	b.ID = uuid.NewString()
	result, err := tx.ExecContext(ctx, s.bind("INSERT INTO usage_buckets (id,tenant_id,namespace,workload_uid,workload_kind,workload_name,flavor,bucket_start,cpu_millis,memory_mib,vgpu_fraction,storage_gib,cost_micros) SELECT ?,id,namespace,?,?,?,?,?,?,?,?,?,? FROM tenants WHERE id=? ON CONFLICT (workload_uid,bucket_start) DO NOTHING"), b.ID, b.WorkloadUID, b.WorkloadKind, b.WorkloadName, b.Flavor, b.BucketStart.Unix(), b.CPUMillis, b.MemoryMiB, b.VGPUFraction, b.StorageGiB, b.CostMicros, id)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil || n == 0 || !prepaid || b.CostMicros == 0 {
		return err
	}
	_, err = s.appendCredit(ctx, tx, id, "charge", -b.CostMicros, b.ID, "", "system", b.BucketStart)
	return err
}

func (s *Store) AdvanceArrears(ctx context.Context, now time.Time, grace time.Duration) ([]string, error) {
	if err := s.transaction(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, s.bind("UPDATE tenants SET billing_state='suspended' WHERE billing_state='warning' AND balance_micros<0 AND warning_since<=? RETURNING id"), now.Add(-grace).Unix())
		if err != nil {
			return err
		}
		defer rows.Close()
		var transitioned []string
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				return err
			}
			transitioned = append(transitioned, id)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		for _, id := range transitioned {
			if err := s.billingTransition(ctx, tx, id, "suspended", "", now); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, "SELECT namespace FROM tenants WHERE billing_state='suspended'")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var namespaces []string
	for rows.Next() {
		var ns string
		if err := rows.Scan(&ns); err != nil {
			return nil, err
		}
		namespaces = append(namespaces, ns)
	}
	return namespaces, rows.Err()
}

func (s *Store) Settle(ctx context.Context, provider, externalID, tenantID string, amount int64) error {
	if amount <= 0 || externalID == "" || tenantID == "" || provider == "" {
		return ErrOrderConflict
	}
	return s.transaction(ctx, func(tx *sql.Tx) error {
		now := time.Now()
		var exists int
		if err := tx.QueryRowContext(ctx, s.bind("SELECT 1 FROM tenants WHERE id=?"), tenantID).Scan(&exists); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, s.bind("INSERT INTO billing_orders (id,tenant_id,provider,external_id,amount_micros,status,created_at) VALUES (?,?,?,?,?,'pending',?) ON CONFLICT (provider,external_id) DO NOTHING"), uuid.NewString(), tenantID, provider, externalID, amount, now.Unix()); err != nil {
			return err
		}
		result, err := tx.ExecContext(ctx, s.bind("UPDATE billing_orders SET status='paid',paid_at=? WHERE provider=? AND external_id=? AND tenant_id=? AND amount_micros=? AND status='pending'"), now.Unix(), provider, externalID, tenantID, amount)
		if err != nil {
			return err
		}
		n, err := result.RowsAffected()
		if err != nil {
			return err
		}
		var id, status string
		if err := tx.QueryRowContext(ctx, s.bind("SELECT id,status FROM billing_orders WHERE provider=? AND external_id=? AND tenant_id=? AND amount_micros=?"), provider, externalID, tenantID, amount).Scan(&id, &status); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrOrderConflict
			}
			return err
		}
		if status != "paid" {
			return ErrOrderConflict
		}
		if n == 0 {
			return nil
		}
		_, err = s.appendCredit(ctx, tx, tenantID, "topup", amount, id, "", provider, now)
		return err
	})
}

func (s *Store) Ledger(ctx context.Context, id string, limit, offset int) ([]api.LedgerEntry, int, error) {
	var total int
	if err := s.db.QueryRowContext(ctx, s.bind("SELECT COUNT(*) FROM ledger_entries WHERE tenant_id=?"), id).Scan(&total); err != nil {
		return nil, 0, err
	}
	rows, err := s.db.QueryContext(ctx, s.bind("SELECT id,tenant_id,entry_type,amount_micros,balance_after_micros,reference_id,note,created_by,created_at FROM ledger_entries WHERE tenant_id=? ORDER BY created_at DESC,id LIMIT ? OFFSET ?"), id, limit, offset)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []api.LedgerEntry{}
	for rows.Next() {
		var e api.LedgerEntry
		var created int64
		if err := rows.Scan(&e.ID, &e.TenantID, &e.EntryType, &e.AmountMicros, &e.BalanceAfterMicros, &e.ReferenceID, &e.Note, &e.CreatedBy, &created); err != nil {
			return nil, 0, err
		}
		e.CreatedAt = time.Unix(created, 0).UTC()
		out = append(out, e)
	}
	return out, total, rows.Err()
}

func (s *Store) Usage(ctx context.Context, id string, from, to time.Time) ([]api.UsageBucket, error) {
	rows, err := s.db.QueryContext(ctx, s.bind("SELECT id,workload_uid,workload_kind,workload_name,flavor,bucket_start,cpu_millis,memory_mib,vgpu_fraction,storage_gib,cost_micros FROM usage_buckets WHERE tenant_id=? AND bucket_start>=? AND bucket_start<? ORDER BY bucket_start DESC,id"), id, from.Unix(), to.Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []api.UsageBucket{}
	for rows.Next() {
		var b api.UsageBucket
		var start int64
		if err := rows.Scan(&b.ID, &b.WorkloadUID, &b.WorkloadKind, &b.WorkloadName, &b.Flavor, &start, &b.CPUMillis, &b.MemoryMiB, &b.VGPUFraction, &b.StorageGiB, &b.CostMicros); err != nil {
			return nil, err
		}
		b.BucketStart = time.Unix(start, 0).UTC()
		out = append(out, b)
	}
	return out, rows.Err()
}

func (s *Store) DailyUsage(ctx context.Context, id string, from, to time.Time) ([]api.DailyUsage, error) {
	// Round Unix seconds down to UTC midnight, including timestamps before the epoch.
	rows, err := s.db.QueryContext(ctx, s.bind(`SELECT bucket_start - (bucket_start % 86400 + 86400) % 86400 AS day_start,
		CAST(SUM(cost_micros) AS BIGINT), SUM(vgpu_fraction) / 60.0
		FROM usage_buckets WHERE tenant_id=? AND bucket_start>=? AND bucket_start<?
		GROUP BY day_start ORDER BY day_start`), id, from.Unix(), to.Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	days := []api.DailyUsage{}
	for rows.Next() {
		var day api.DailyUsage
		var start int64
		if err := rows.Scan(&start, &day.CostMicros, &day.GPUHours); err != nil {
			return nil, err
		}
		day.Day = time.Unix(start, 0).UTC()
		days = append(days, day)
	}
	return days, rows.Err()
}

type TenantSpend struct {
	Month, Total int64
	GPUHours     float64
}

func (s *Store) TenantSpends(ctx context.Context, month time.Time) (map[string]TenantSpend, error) {
	rows, err := s.db.QueryContext(ctx, s.bind(`SELECT tenant_id,
		SUM(CASE WHEN bucket_start>=? THEN cost_micros ELSE 0 END),
		SUM(cost_micros), SUM(vgpu_fraction)
		FROM usage_buckets GROUP BY tenant_id`), month.Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	spends := make(map[string]TenantSpend)
	for rows.Next() {
		var id string
		var spend TenantSpend
		if err := rows.Scan(&id, &spend.Month, &spend.Total, &spend.GPUHours); err != nil {
			return nil, err
		}
		spend.GPUHours /= 60
		spends[id] = spend
	}
	return spends, rows.Err()
}

func (s *Store) Spend(ctx context.Context, id string, month time.Time) (breakdown []api.BillingBreakdown, monthly, total int64, err error) {
	rows, err := s.db.QueryContext(ctx, s.bind("SELECT flavor,workload_kind,SUM(cpu_millis),SUM(memory_mib),SUM(vgpu_fraction),SUM(cost_micros),SUM(CASE WHEN bucket_start>=? THEN cost_micros ELSE 0 END) FROM usage_buckets WHERE tenant_id=? GROUP BY flavor,workload_kind ORDER BY flavor,workload_kind"), month.Unix(), id)
	if err != nil {
		return nil, 0, 0, err
	}
	defer rows.Close()
	breakdown = []api.BillingBreakdown{}
	for rows.Next() {
		var b api.BillingBreakdown
		var cpu, memory, m float64
		var spend int64
		if err := rows.Scan(&b.Flavor, &b.Kind, &cpu, &memory, &m, &b.CostMicros, &spend); err != nil {
			return nil, 0, 0, err
		}
		b.CPUCoreHours, b.MemoryGiBHours, b.GPUHours = cpu/60000, memory/61440, m/60
		breakdown = append(breakdown, b)
		monthly += spend
		total += b.CostMicros
	}
	return breakdown, monthly, total, rows.Err()
}
