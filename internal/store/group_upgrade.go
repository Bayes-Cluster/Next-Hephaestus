package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

func (s *Store) upgradeGroupBilling(ctx context.Context, tx *sql.Tx) error {
	probe := "SELECT COUNT(*) FROM pragma_table_info('groups') WHERE name='balance_micros'"
	if s.postgres {
		probe = "SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=current_schema() AND table_name='groups' AND column_name='balance_micros'"
	}
	var current int
	if err := tx.QueryRowContext(ctx, probe).Scan(&current); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS legacy_workload_groups (
		tenant_id TEXT PRIMARY KEY REFERENCES tenants(id), group_id TEXT NOT NULL REFERENCES groups(id)
	)`); err != nil {
		return err
	}
	if current == 0 {
		if err := s.convertTenantBilling(ctx, tx); err != nil {
			return err
		}
	}
	for _, stmt := range []string{
		"CREATE INDEX IF NOT EXISTS usage_group_time ON usage_buckets (group_id,bucket_start)",
		"CREATE INDEX IF NOT EXISTS ledger_group_time ON ledger_entries (group_id,created_at)",
	} {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) convertTenantBilling(ctx context.Context, tx *sql.Tx) error {
	var ambiguous string
	err := tx.QueryRowContext(ctx, `SELECT t.id FROM tenants t WHERE
		(t.default_group_id IS NOT NULL AND NOT EXISTS (SELECT 1 FROM group_members m WHERE m.tenant_id=t.id AND m.group_id=t.default_group_id))
		OR (t.default_group_id IS NULL AND (SELECT COUNT(*) FROM group_members m WHERE m.tenant_id=t.id)>1)
		ORDER BY t.id LIMIT 1`).Scan(&ambiguous)
	if err == nil {
		return fmt.Errorf("tenant %q needs a valid default group before upgrade", ambiguous)
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	statements := []string{
		`ALTER TABLE groups ADD COLUMN cluster_queue TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE groups ADD COLUMN cohort TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE groups ADD COLUMN allowed_datasets TEXT NOT NULL DEFAULT 'null'`,
		`ALTER TABLE groups ADD COLUMN billing_state TEXT NOT NULL DEFAULT 'normal'`,
		`ALTER TABLE groups ADD COLUMN balance_micros BIGINT NOT NULL DEFAULT 0`,
		`ALTER TABLE groups ADD COLUMN warning_since BIGINT`,
		`INSERT INTO groups (id) SELECT 'legacy-' || id FROM tenants t
			WHERE NOT EXISTS (SELECT 1 FROM group_members m WHERE m.tenant_id=t.id)`,
		`INSERT INTO group_members (group_id,tenant_id,role) SELECT 'legacy-' || id,id,'admin' FROM tenants t
			WHERE NOT EXISTS (SELECT 1 FROM group_members m WHERE m.tenant_id=t.id)`,
		`UPDATE tenants SET default_group_id=(SELECT MIN(group_id) FROM group_members WHERE tenant_id=tenants.id)
			WHERE default_group_id IS NULL`,
		`INSERT INTO legacy_workload_groups SELECT id,default_group_id FROM tenants`,
	}
	for _, stmt := range statements {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return err
		}
	}
	// A group may receive several balances. Require identical governance before sharing access.
	err = tx.QueryRowContext(ctx, `SELECT default_group_id FROM tenants GROUP BY default_group_id
		HAVING COUNT(DISTINCT cluster_queue)>1 OR COUNT(DISTINCT cohort)>1 OR COUNT(DISTINCT allowed_datasets)>1
		ORDER BY default_group_id LIMIT 1`).Scan(&ambiguous)
	if err == nil {
		return fmt.Errorf("group %q has conflicting tenant queue or dataset policies", ambiguous)
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE groups SET
		cluster_queue=source.cluster_queue,cohort=source.cohort,allowed_datasets=source.allowed_datasets,
		balance_micros=source.balance,
		billing_state=CASE WHEN source.balance>=0 THEN 'normal' WHEN source.suspended>0 THEN 'suspended' ELSE 'warning' END,
		warning_since=CASE WHEN source.balance<0 THEN source.warning ELSE NULL END
		FROM (SELECT default_group_id,MAX(cluster_queue) AS cluster_queue,MAX(cohort) AS cohort,
			MAX(allowed_datasets) AS allowed_datasets,SUM(balance_micros) AS balance,
			SUM(CASE WHEN billing_state='suspended' THEN 1 ELSE 0 END) AS suspended,
			MIN(warning_since) AS warning FROM tenants GROUP BY default_group_id) source
		WHERE groups.id=source.default_group_id`); err != nil {
		return err
	}

	tables := []struct{ name, columns, values string }{
		{"usage_buckets", "id,tenant_id,group_id,namespace,workload_uid,workload_kind,workload_name,flavor,bucket_start,cpu_millis,memory_mib,vgpu_fraction,storage_gib,cost_micros",
			"old.id,old.tenant_id,m.group_id,namespace,workload_uid,workload_kind,workload_name,flavor,bucket_start,cpu_millis,memory_mib,vgpu_fraction,storage_gib,cost_micros"},
		{"ledger_entries", "id,group_id,tenant_id,entry_type,amount_micros,balance_after_micros,reference_id,note,created_by,created_at",
			`old.id,m.group_id,old.tenant_id,entry_type,amount_micros,
			(SELECT balance_micros FROM groups WHERE id=m.group_id)
			- SUM(amount_micros) OVER (PARTITION BY m.group_id)
			+ SUM(amount_micros) OVER (PARTITION BY m.group_id ORDER BY created_at,old.id ROWS UNBOUNDED PRECEDING),
			reference_id,note,created_by,created_at`},
		{"billing_orders", "id,group_id,provider,external_id,amount_micros,status,created_at,paid_at",
			"old.id,m.group_id,provider,external_id,amount_micros,status,created_at,paid_at"},
	}
	for _, table := range tables {
		prefix := "CREATE TABLE IF NOT EXISTS " + table.name + " "
		for _, ddl := range migrations {
			if !strings.HasPrefix(ddl, prefix) {
				continue
			}
			next := table.name + "_group"
			for _, stmt := range []string{
				"CREATE TABLE " + next + " " + strings.TrimPrefix(ddl, prefix),
				"INSERT INTO " + next + " (" + table.columns + ") SELECT " + table.values +
					" FROM " + table.name + " old JOIN legacy_workload_groups m ON m.tenant_id=old.tenant_id",
				"DROP TABLE " + table.name,
				"ALTER TABLE " + next + " RENAME TO " + table.name,
			} {
				if _, err := tx.ExecContext(ctx, stmt); err != nil {
					return fmt.Errorf("%s: %w", table.name, err)
				}
			}
			break
		}
	}
	for _, column := range []string{"cluster_queue", "cohort", "allowed_datasets", "billing_state", "balance_micros", "warning_since"} {
		if _, err := tx.ExecContext(ctx, "ALTER TABLE tenants DROP COLUMN "+column); err != nil {
			return err
		}
	}
	_, err = tx.ExecContext(ctx, "ALTER TABLE catalog_flavors DROP COLUMN local_queue")
	return err
}

// LegacyWorkloadGroup identifies the paying group assigned during the schema upgrade.
func (s *Store) LegacyWorkloadGroup(ctx context.Context, namespace string) (tenantID, groupID string, err error) {
	err = s.db.QueryRowContext(ctx, s.bind(`SELECT t.id,m.group_id FROM tenants t
		JOIN legacy_workload_groups m ON m.tenant_id=t.id WHERE t.namespace=?`), namespace).Scan(&tenantID, &groupID)
	return
}
