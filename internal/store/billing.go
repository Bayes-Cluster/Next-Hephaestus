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

// appendCredit moves a group's balance and appends the entry to its ledger. tenantID names the
// member whose usage or action produced the entry and is empty when no member caused it.
func (s *Store) appendCredit(ctx context.Context, tx *sql.Tx, groupID, kind string, amount int64, ref, note, actor, tenantID string, when time.Time) (api.LedgerEntry, error) {
	e := api.LedgerEntry{ID: uuid.NewString(), GroupID: groupID, TenantID: tenantID, EntryType: kind, AmountMicros: amount, ReferenceID: ref, Note: note, CreatedBy: actor, CreatedAt: when.UTC().Truncate(time.Second)}
	var balance int64
	var state string
	var warning sql.NullInt64
	query := "SELECT balance_micros,billing_state,warning_since FROM groups WHERE id=?"
	if s.postgres {
		query += " FOR UPDATE"
	}
	if err := tx.QueryRowContext(ctx, s.bind(query), groupID).Scan(&balance, &state, &warning); err != nil {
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
	if _, err := tx.ExecContext(ctx, s.bind("UPDATE groups SET balance_micros=?,billing_state=?,warning_since=? WHERE id=?"), e.BalanceAfterMicros, state, warning, groupID); err != nil {
		return e, err
	}
	_, err := tx.ExecContext(ctx, s.bind("INSERT INTO ledger_entries (id,group_id,tenant_id,entry_type,amount_micros,balance_after_micros,reference_id,note,created_by,created_at) VALUES (?,?,?,?,?,?,?,?,?,?)"), e.ID, groupID, nullableString(tenantID), kind, amount, e.BalanceAfterMicros, ref, note, actor, e.CreatedAt.Unix())
	if err == nil && state != previous {
		err = s.billingTransition(ctx, tx, groupID, state, e.ID, when)
	}
	return e, err
}

func nullableString(value string) sql.NullString {
	return sql.NullString{String: value, Valid: value != ""}
}

// Credit appends an administrator's manual entry to a group's ledger.
func (s *Store) Credit(ctx context.Context, groupID, kind string, amount int64, note, actor, tenantID string) (e api.LedgerEntry, err error) {
	err = s.transaction(ctx, func(tx *sql.Tx) error {
		e, err = s.appendCredit(ctx, tx, groupID, kind, amount, "", note, actor, tenantID, time.Now())
		if err != nil {
			return err
		}
		return s.audit(ctx, tx, actor, "billing."+kind, groupID, e.ID)
	})
	return
}

func (s *Store) Meter(ctx context.Context, tenantID, groupID string, b api.UsageBucket, prepaid bool) error {
	return s.MeterBatch(ctx, tenantID, groupID, []api.UsageBucket{b}, prepaid)
}

// MeterBatch records a tenant's usage under a group. Prepaid mode also charges each bucket to
// the group and attributes the charge to the tenant.
func (s *Store) MeterBatch(ctx context.Context, tenantID, groupID string, buckets []api.UsageBucket, prepaid bool) error {
	return s.transaction(ctx, func(tx *sql.Tx) error {
		if s.postgres && prepaid {
			// Serialize prepaid batches before they can acquire usage-key locks.
			var locked string
			err := tx.QueryRowContext(ctx, "SELECT id FROM groups WHERE id=$1 FOR UPDATE", groupID).Scan(&locked)
			if errors.Is(err, sql.ErrNoRows) {
				return nil
			}
			if err != nil {
				return err
			}
		}
		for _, b := range buckets {
			if err := s.meter(ctx, tx, tenantID, groupID, b, prepaid); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *Store) meter(ctx context.Context, tx *sql.Tx, tenantID, groupID string, b api.UsageBucket, prepaid bool) error {
	b.ID = uuid.NewString()
	result, err := tx.ExecContext(ctx, s.bind("INSERT INTO usage_buckets (id,tenant_id,group_id,namespace,workload_uid,workload_kind,workload_name,flavor,bucket_start,cpu_millis,memory_mib,vgpu_fraction,storage_gib,cost_micros) SELECT ?,t.id,?,t.namespace,?,?,?,?,?,?,?,?,?,? FROM tenants t WHERE t.id=? ON CONFLICT (workload_uid,bucket_start) DO NOTHING"), b.ID, groupID, b.WorkloadUID, b.WorkloadKind, b.WorkloadName, b.Flavor, b.BucketStart.Unix(), b.CPUMillis, b.MemoryMiB, b.VGPUFraction, b.StorageGiB, b.CostMicros, tenantID)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil || n == 0 || !prepaid || b.CostMicros == 0 {
		return err
	}
	_, err = s.appendCredit(ctx, tx, groupID, "charge", -b.CostMicros, b.ID, "", "system", tenantID, b.BucketStart)
	return err
}

// AdvanceArrears suspends groups whose warning outlived the grace period and returns every
// group that is suspended.
func (s *Store) AdvanceArrears(ctx context.Context, now time.Time, grace time.Duration) ([]string, error) {
	if err := s.transaction(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, s.bind("UPDATE groups SET billing_state='suspended' WHERE billing_state='warning' AND balance_micros<0 AND warning_since<=? RETURNING id"), now.Add(-grace).Unix())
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
	rows, err := s.db.QueryContext(ctx, "SELECT id FROM groups WHERE billing_state='suspended'")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var suspended []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		suspended = append(suspended, id)
	}
	return suspended, rows.Err()
}

func (s *Store) Settle(ctx context.Context, provider, externalID, groupID string, amount int64) error {
	if amount <= 0 || externalID == "" || groupID == "" || provider == "" {
		return ErrOrderConflict
	}
	return s.transaction(ctx, func(tx *sql.Tx) error {
		now := time.Now()
		var exists int
		query := "SELECT 1 FROM groups WHERE id=?"
		if s.postgres {
			// Lock the group before touching orders. Inserting an order takes
			// an FK KEY SHARE lock, which must never precede this write lock.
			query += " FOR UPDATE"
		}
		if err := tx.QueryRowContext(ctx, s.bind(query), groupID).Scan(&exists); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, s.bind("INSERT INTO billing_orders (id,group_id,provider,external_id,amount_micros,status,created_at) VALUES (?,?,?,?,?,'pending',?) ON CONFLICT (provider,external_id) DO NOTHING"), uuid.NewString(), groupID, provider, externalID, amount, now.Unix()); err != nil {
			return err
		}
		result, err := tx.ExecContext(ctx, s.bind("UPDATE billing_orders SET status='paid',paid_at=? WHERE provider=? AND external_id=? AND group_id=? AND amount_micros=? AND status='pending'"), now.Unix(), provider, externalID, groupID, amount)
		if err != nil {
			return err
		}
		n, err := result.RowsAffected()
		if err != nil {
			return err
		}
		var id, status string
		if err := tx.QueryRowContext(ctx, s.bind("SELECT id,status FROM billing_orders WHERE provider=? AND external_id=? AND group_id=? AND amount_micros=?"), provider, externalID, groupID, amount).Scan(&id, &status); err != nil {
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
		_, err = s.appendCredit(ctx, tx, groupID, "topup", amount, id, "", provider, "", now)
		return err
	})
}

const bucketColumns = "id,tenant_id,group_id,workload_uid,workload_kind,workload_name,flavor,bucket_start,cpu_millis,memory_mib,vgpu_fraction,storage_gib,cost_micros"

func scanBucket(row scanner) (b api.UsageBucket, err error) {
	var start int64
	if err = row.Scan(&b.ID, &b.TenantID, &b.GroupID, &b.WorkloadUID, &b.WorkloadKind, &b.WorkloadName, &b.Flavor, &start, &b.CPUMillis, &b.MemoryMiB, &b.VGPUFraction, &b.StorageGiB, &b.CostMicros); err != nil {
		return
	}
	b.BucketStart = time.Unix(start, 0).UTC()
	return
}

// Ledger returns one page of a group's entries and their total. A member tenant sees only its
// own rows (member set, which also hides the group-level top-ups that carry no tenant); an
// empty member lists every row.
func (s *Store) Ledger(ctx context.Context, groupID, member string, limit, offset int) ([]api.LedgerEntry, int, error) {
	own, ownArgs := "", []any{}
	if member != "" {
		own, ownArgs = " AND l.tenant_id=?", []any{member}
	}
	var total int
	if err := s.db.QueryRowContext(ctx, s.bind("SELECT COUNT(*) FROM ledger_entries l WHERE l.group_id=?"+own),
		append([]any{groupID}, ownArgs...)...).Scan(&total); err != nil {
		return nil, 0, err
	}
	rows, err := s.db.QueryContext(ctx, s.bind(`SELECT l.id,COALESCE(l.tenant_id,''),COALESCE(t.username,''),l.entry_type,l.amount_micros,l.balance_after_micros,l.reference_id,l.note,l.created_by,l.created_at
		FROM ledger_entries l LEFT JOIN tenants t ON t.id=l.tenant_id
		WHERE l.group_id=?`+own+` ORDER BY l.created_at DESC,l.id LIMIT ? OFFSET ?`),
		append([]any{groupID}, append(ownArgs, limit, offset)...)...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []api.LedgerEntry{}
	for rows.Next() {
		var e api.LedgerEntry
		var created int64
		if err := rows.Scan(&e.ID, &e.TenantID, &e.Username, &e.EntryType, &e.AmountMicros, &e.BalanceAfterMicros, &e.ReferenceID, &e.Note, &e.CreatedBy, &created); err != nil {
			return nil, 0, err
		}
		e.GroupID, e.CreatedAt = groupID, time.Unix(created, 0).UTC()
		out = append(out, e)
	}
	return out, total, rows.Err()
}

// Usage returns a group's usage buckets; a member tenant sees only its own (member set).
func (s *Store) Usage(ctx context.Context, groupID, member string, from, to time.Time) ([]api.UsageBucket, error) {
	own, ownArgs := "", []any{}
	if member != "" {
		own, ownArgs = " AND tenant_id=?", []any{member}
	}
	rows, err := s.db.QueryContext(ctx, s.bind("SELECT "+bucketColumns+" FROM usage_buckets WHERE group_id=?"+own+" AND bucket_start>=? AND bucket_start<? ORDER BY bucket_start DESC,id"),
		append([]any{groupID}, append(ownArgs, from.Unix(), to.Unix())...)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []api.UsageBucket{}
	for rows.Next() {
		b, err := scanBucket(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

// DailyUsage collapses a group's buckets into UTC-day rows; a member tenant sees only its own
// (member set), the way Usage does.
func (s *Store) DailyUsage(ctx context.Context, groupID, member string, from, to time.Time) ([]api.DailyUsage, error) {
	own, ownArgs := "", []any{}
	if member != "" {
		own, ownArgs = " AND tenant_id=?", []any{member}
	}
	// Round Unix seconds down to UTC midnight, including timestamps before the epoch.
	rows, err := s.db.QueryContext(ctx, s.bind(`SELECT bucket_start - (bucket_start % 86400 + 86400) % 86400 AS day_start,
		CAST(SUM(cost_micros) AS BIGINT), SUM(vgpu_fraction) / 60.0
		FROM usage_buckets WHERE group_id=?`+own+` AND bucket_start>=? AND bucket_start<?
		GROUP BY day_start ORDER BY day_start`), append([]any{groupID}, append(ownArgs, from.Unix(), to.Unix())...)...)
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

// GroupBillings returns the standing of every group: its balance and state, what was topped up
// and what was spent.
func (s *Store) GroupBillings(ctx context.Context, month time.Time) ([]api.GroupBilling, error) {
	rows, err := s.db.QueryContext(ctx, s.bind(`SELECT g.id,g.display_name,g.billing_state,g.balance_micros,COALESCE(c.topup,0),COALESCE(u.month_spend,0),COALESCE(u.total_spend,0),COALESCE(u.gpu,0)/60.0
		FROM groups g
		LEFT JOIN (SELECT group_id, CAST(SUM(CASE WHEN entry_type IN ('topup','grant') AND amount_micros>0 THEN amount_micros ELSE 0 END) AS BIGINT) topup
			FROM ledger_entries GROUP BY group_id) c ON c.group_id=g.id
		LEFT JOIN (SELECT group_id, CAST(SUM(CASE WHEN bucket_start>=? THEN cost_micros ELSE 0 END) AS BIGINT) month_spend,
			CAST(SUM(cost_micros) AS BIGINT) total_spend, SUM(vgpu_fraction) gpu FROM usage_buckets GROUP BY group_id) u ON u.group_id=g.id
		ORDER BY g.id`), month.Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []api.GroupBilling{}
	for rows.Next() {
		var g api.GroupBilling
		if err := rows.Scan(&g.ID, &g.DisplayName, &g.BillingState, &g.BalanceMicros, &g.TopupMicros, &g.MonthSpendMicros, &g.TotalSpendMicros, &g.GPUHours); err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

func (s *Store) Spend(ctx context.Context, groupID string, month time.Time) (breakdown []api.BillingBreakdown, monthly, total int64, err error) {
	rows, err := s.db.QueryContext(ctx, s.bind("SELECT flavor,workload_kind,SUM(cpu_millis),SUM(memory_mib),SUM(vgpu_fraction),SUM(cost_micros),SUM(CASE WHEN bucket_start>=? THEN cost_micros ELSE 0 END) FROM usage_buckets WHERE group_id=? GROUP BY flavor,workload_kind ORDER BY flavor,workload_kind"), month.Unix(), groupID)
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
