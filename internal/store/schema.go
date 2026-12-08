package store

import (
	"context"
	"database/sql"
)

var migrations = []string{
	`CREATE TABLE IF NOT EXISTS tenants (
  id TEXT PRIMARY KEY, issuer TEXT NOT NULL, subject TEXT,
  username TEXT NOT NULL, email TEXT NOT NULL, namespace TEXT NOT NULL UNIQUE,
  auth_source TEXT NOT NULL, gitea_source_id BIGINT NOT NULL DEFAULT 0,
  status TEXT NOT NULL, role TEXT NOT NULL, isolation_profile TEXT NOT NULL DEFAULT '',
  created_at BIGINT NOT NULL, last_seen_at BIGINT, UNIQUE (issuer,subject)
 )`,
	`CREATE TABLE IF NOT EXISTS groups (
	id TEXT PRIMARY KEY, cluster_queue TEXT NOT NULL DEFAULT '', cohort TEXT NOT NULL DEFAULT '',
	allowed_datasets TEXT NOT NULL DEFAULT 'null', billing_state TEXT NOT NULL DEFAULT 'normal',
	balance_micros BIGINT NOT NULL DEFAULT 0, warning_since BIGINT
 )`,
	`CREATE TABLE IF NOT EXISTS group_members (
		group_id TEXT NOT NULL REFERENCES groups(id),
		tenant_id TEXT NOT NULL REFERENCES tenants(id),
		role TEXT NOT NULL CHECK (role IN ('admin','member')),
		PRIMARY KEY (tenant_id,group_id)
	)`,
	`CREATE TABLE IF NOT EXISTS retired_group_ids (
		group_id TEXT PRIMARY KEY, retired_at BIGINT NOT NULL
	)`,
	`DROP TABLE IF EXISTS legacy_workload_groups`,
	`CREATE TABLE IF NOT EXISTS artifacts (
		id TEXT PRIMARY KEY, tenant_id TEXT NOT NULL REFERENCES tenants(id),
		owner TEXT NOT NULL, name TEXT NOT NULL, type TEXT NOT NULL CHECK(type IN ('dataset','model')),
		deleted BOOLEAN NOT NULL DEFAULT FALSE, UNIQUE(owner,name)
	)`,
	`CREATE TABLE IF NOT EXISTS artifact_versions (
		id TEXT PRIMARY KEY, artifact_id TEXT NOT NULL REFERENCES artifacts(id),
		version INTEGER NOT NULL, status TEXT NOT NULL CHECK(status IN
		('private','pending_approval','rejected','copying','approved','failed')),
		predecessor INTEGER NOT NULL DEFAULT 0,
		copy_attempt INTEGER NOT NULL DEFAULT 0,
		UNIQUE(artifact_id,version)
	)`,
	`CREATE INDEX IF NOT EXISTS artifact_versions_status ON artifact_versions(status)`,
	`CREATE TABLE IF NOT EXISTS platform_settings (name TEXT PRIMARY KEY, enabled BOOLEAN NOT NULL)`,
	`CREATE UNIQUE INDEX IF NOT EXISTS tenants_preprovision ON tenants (issuer,username) WHERE subject IS NULL`,
	`CREATE TABLE IF NOT EXISTS sessions (
  token_hash TEXT PRIMARY KEY, tenant_id TEXT NOT NULL REFERENCES tenants(id),
  groups_json TEXT NOT NULL, expires_at BIGINT NOT NULL
 )`,
	`CREATE INDEX IF NOT EXISTS sessions_expires ON sessions (expires_at)`,
	`CREATE TABLE IF NOT EXISTS usage_buckets (
  id TEXT PRIMARY KEY, tenant_id TEXT NOT NULL REFERENCES tenants(id), group_id TEXT NOT NULL REFERENCES groups(id),
  namespace TEXT NOT NULL, workload_uid TEXT NOT NULL, workload_kind TEXT NOT NULL, workload_name TEXT NOT NULL,
  flavor TEXT NOT NULL, bucket_start BIGINT NOT NULL, cpu_millis BIGINT NOT NULL, memory_mib BIGINT NOT NULL,
  vgpu_fraction DOUBLE PRECISION NOT NULL, storage_gib DOUBLE PRECISION NOT NULL,
  cost_micros BIGINT NOT NULL, UNIQUE (workload_uid,bucket_start)
 )`,
	`CREATE TABLE IF NOT EXISTS ledger_entries (
  id TEXT PRIMARY KEY, group_id TEXT NOT NULL REFERENCES groups(id), tenant_id TEXT REFERENCES tenants(id),
  entry_type TEXT NOT NULL, amount_micros BIGINT NOT NULL, balance_after_micros BIGINT NOT NULL,
  reference_id TEXT NOT NULL, note TEXT NOT NULL, created_by TEXT NOT NULL, created_at BIGINT NOT NULL
 )`,
	`CREATE INDEX IF NOT EXISTS usage_group_time ON usage_buckets (group_id,bucket_start)`,
	`CREATE INDEX IF NOT EXISTS ledger_group_time ON ledger_entries (group_id,created_at)`,
	`CREATE TABLE IF NOT EXISTS billing_orders (
  id TEXT PRIMARY KEY, group_id TEXT NOT NULL REFERENCES groups(id), provider TEXT NOT NULL,
  external_id TEXT NOT NULL, amount_micros BIGINT NOT NULL, status TEXT NOT NULL,
  created_at BIGINT NOT NULL, paid_at BIGINT, UNIQUE (provider,external_id)
 )`,
	`CREATE TABLE IF NOT EXISTS audit_logs (
  id TEXT PRIMARY KEY, actor TEXT NOT NULL, action TEXT NOT NULL, target TEXT NOT NULL,
  detail_json TEXT NOT NULL, created_at BIGINT NOT NULL
 )`,
	`CREATE TABLE IF NOT EXISTS storage_sources (
  tenant_id TEXT NOT NULL REFERENCES tenants(id), name TEXT NOT NULL,
  endpoint TEXT NOT NULL, bucket TEXT NOT NULL, region TEXT NOT NULL, prefix TEXT NOT NULL,
  force_path_style BOOLEAN NOT NULL, secret_name TEXT NOT NULL, PRIMARY KEY (tenant_id,name)
 )`,
	`CREATE TABLE IF NOT EXISTS data_exports (
  id TEXT PRIMARY KEY, tenant_id TEXT NOT NULL REFERENCES tenants(id),
  source_type TEXT NOT NULL, source_name TEXT NOT NULL, source_uid TEXT NOT NULL, source_path TEXT NOT NULL,
  destination TEXT NOT NULL, status TEXT NOT NULL, attempts INTEGER NOT NULL,
  error_message TEXT NOT NULL, object_count BIGINT NOT NULL, bytes_transferred BIGINT NOT NULL,
  created_at BIGINT NOT NULL, updated_at BIGINT NOT NULL
 )`,
	`CREATE INDEX IF NOT EXISTS exports_status_updated ON data_exports (status,updated_at)`,
	`CREATE TABLE IF NOT EXISTS catalog_images (
  name TEXT PRIMARY KEY, image TEXT NOT NULL, description TEXT NOT NULL,
  default_ports_json TEXT NOT NULL, devpod_command_json TEXT NOT NULL, updated_at BIGINT NOT NULL
 )`,
	`CREATE TABLE IF NOT EXISTS catalog_flavors (
  name TEXT PRIMARY KEY, description TEXT NOT NULL, cpu TEXT NOT NULL,
  memory TEXT NOT NULL, gpu_count BIGINT NOT NULL, gpu_memory_mb BIGINT NOT NULL,
  gpu_cores_pct BIGINT NOT NULL, gpu_resource TEXT NOT NULL, hourly_rate_micros BIGINT,
  supported_kinds_json TEXT NOT NULL, max_shm_size TEXT NOT NULL, max_scratch_size TEXT NOT NULL,
  card_memory_mib BIGINT NOT NULL, isolation_profile TEXT NOT NULL, runtime_class TEXT NOT NULL,
  node_selector_json TEXT NOT NULL, tolerations_json TEXT NOT NULL, sort_order BIGINT NOT NULL, updated_at BIGINT NOT NULL
 )`,
	`CREATE TABLE IF NOT EXISTS rate_card_versions (
  version BIGINT PRIMARY KEY, currency TEXT NOT NULL, cpu_core_hour_micros BIGINT NOT NULL,
  memory_gib_hour_micros BIGINT NOT NULL, gpu_hour_micros BIGINT NOT NULL, storage_gib_day_micros BIGINT NOT NULL,
  flavor_rates_json TEXT NOT NULL, created_by TEXT NOT NULL, created_at BIGINT NOT NULL
 )`,
	`CREATE TABLE IF NOT EXISTS job_history_pod_evidence (
		uid TEXT PRIMARY KEY, namespace TEXT NOT NULL, owner_uid TEXT NOT NULL,
		created_at BIGINT NOT NULL, exit_code INTEGER
	)`,
	`CREATE INDEX IF NOT EXISTS job_history_pod_owner ON job_history_pod_evidence (owner_uid,created_at)`,
	`CREATE TABLE IF NOT EXISTS job_history_starts (uid TEXT PRIMARY KEY, started_at BIGINT NOT NULL)`,
	`CREATE TABLE IF NOT EXISTS job_history_owners (
		uid TEXT PRIMARY KEY, namespace TEXT NOT NULL, owner_uid TEXT NOT NULL
	)`,
	`CREATE INDEX IF NOT EXISTS job_history_owner ON job_history_owners (namespace,owner_uid)`,
	`CREATE TABLE IF NOT EXISTS job_history_exits (
		uid TEXT PRIMARY KEY, namespace TEXT NOT NULL, owner_uid TEXT NOT NULL, exit_code INTEGER NOT NULL
	)`,
	`CREATE INDEX IF NOT EXISTS job_history_exit_owner ON job_history_exits (namespace,owner_uid)`,
	`CREATE TABLE IF NOT EXISTS job_history (
		uid TEXT PRIMARY KEY, tenant_id TEXT NOT NULL, group_id TEXT NOT NULL,
		created_at BIGINT NOT NULL, terminal BOOLEAN NOT NULL, body TEXT NOT NULL
	)`,
	`CREATE INDEX IF NOT EXISTS job_history_scope ON job_history (tenant_id,group_id,created_at,uid)`,
	`CREATE TABLE IF NOT EXISTS job_metric_cursors (
		job_uid TEXT PRIMARY KEY, revision BIGINT NOT NULL, body TEXT NOT NULL
	)`,
	`CREATE TABLE IF NOT EXISTS job_metrics (
		job_uid TEXT NOT NULL, tag TEXT NOT NULL, step BIGINT NOT NULL,
		wall_time DOUBLE PRECISION NOT NULL, value DOUBLE PRECISION NOT NULL, rank BIGINT NOT NULL,
		PRIMARY KEY (job_uid,tag,step)
	)`,
	`CREATE INDEX IF NOT EXISTS job_metrics_sample ON job_metrics (job_uid,rank,tag,step)`,
	`CREATE TABLE IF NOT EXISTS job_logs (
		job_uid TEXT NOT NULL, pod_uid TEXT NOT NULL, pod_name TEXT NOT NULL,
		container TEXT NOT NULL, previous BOOLEAN NOT NULL, reason TEXT NOT NULL, data BYTEA NOT NULL,
		PRIMARY KEY (job_uid,pod_uid,container,previous)
	)`,
	`CREATE TABLE IF NOT EXISTS artifact_imports (
		version_id TEXT PRIMARY KEY REFERENCES artifact_versions(id), tenant_id TEXT NOT NULL REFERENCES tenants(id),
		group_id TEXT NOT NULL, source TEXT NOT NULL DEFAULT '', job_uid TEXT NOT NULL DEFAULT '', idempotency_key TEXT NOT NULL,
		phase TEXT NOT NULL CHECK (phase IN ('awaiting_upload','importing','recovery_paused','imported','failed')),
		origin TEXT NOT NULL CHECK (origin IN ('upload','manual')), error TEXT NOT NULL DEFAULT '',
		created_at BIGINT NOT NULL, recovery_until BIGINT NOT NULL DEFAULT 0, UNIQUE (tenant_id,idempotency_key)
	)`,
	`CREATE TABLE IF NOT EXISTS artifact_uploads (
		id TEXT PRIMARY KEY, version_id TEXT NOT NULL REFERENCES artifact_versions(id),
		tenant_id TEXT NOT NULL REFERENCES tenants(id), group_id TEXT NOT NULL,
		size_bytes BIGINT NOT NULL, expires BIGINT NOT NULL,
		confirmed BOOLEAN NOT NULL DEFAULT FALSE, cleaned BOOLEAN NOT NULL DEFAULT FALSE
	)`,
	`CREATE TABLE IF NOT EXISTS api_tokens (
		id TEXT PRIMARY KEY, tenant_id TEXT NOT NULL REFERENCES tenants(id),
		name TEXT NOT NULL, token_hash TEXT NOT NULL UNIQUE, scope_json TEXT NOT NULL,
		expires_at BIGINT NOT NULL, revoked_at BIGINT, created_at BIGINT NOT NULL
	)`,
	`CREATE TABLE IF NOT EXISTS git_credentials (
		tenant_id TEXT NOT NULL REFERENCES tenants(id), host TEXT NOT NULL, secret_name TEXT NOT NULL,
		PRIMARY KEY (tenant_id,host)
	)`,
	`CREATE TABLE IF NOT EXISTS app_login_grants (
		grant_hash TEXT PRIMARY KEY, tenant_id TEXT NOT NULL REFERENCES tenants(id), expires_at BIGINT NOT NULL
	)`,
}

func (s *Store) migrateEvents(ctx context.Context, tx *sql.Tx) error {
	id := "INTEGER PRIMARY KEY AUTOINCREMENT"
	if s.postgres {
		id = "BIGSERIAL PRIMARY KEY"
	}
	if _, err := tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS platform_events (
		id `+id+`, event_key TEXT NOT NULL UNIQUE, tenant_id TEXT NOT NULL REFERENCES tenants(id),
		kind TEXT NOT NULL, resource_kind TEXT NOT NULL, resource_name TEXT NOT NULL,
		severity TEXT NOT NULL CHECK (severity IN ('info','warning','error')),
		title TEXT NOT NULL, message TEXT NOT NULL, metadata_json TEXT NOT NULL, created_at BIGINT NOT NULL
	)`); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, "CREATE INDEX IF NOT EXISTS events_tenant_id ON platform_events (tenant_id,id)")
	return err
}

func migrateTenantColumns(ctx context.Context, tx *sql.Tx, name string, columns ...string) error {
	return migrateColumns(ctx, tx, name, "tenants", columns...)
}

func migrateColumns(ctx context.Context, tx *sql.Tx, name, table string, columns ...string) error {
	if _, err := tx.ExecContext(ctx, "CREATE TABLE IF NOT EXISTS schema_migrations (name TEXT PRIMARY KEY)"); err != nil {
		return err
	}
	result, err := tx.ExecContext(ctx, "INSERT INTO schema_migrations (name) VALUES ('"+name+"') ON CONFLICT DO NOTHING")
	if err != nil {
		return err
	}
	added, err := result.RowsAffected()
	if err != nil || added == 0 {
		return err
	}
	for _, column := range columns {
		if _, err := tx.ExecContext(ctx, "ALTER TABLE "+table+" ADD COLUMN "+column); err != nil {
			return err
		}
	}
	return nil
}

// dropColumn removes a column no reader or writer names, when it exists. The existence probe
// differs per driver; the drop itself needs SQLite 3.35 or newer, which the bundled driver
// provides.
func (s *Store) dropColumn(ctx context.Context, tx *sql.Tx, table, column string) error {
	probe := "SELECT COUNT(*) FROM pragma_table_info('" + table + "') WHERE name='" + column + "'"
	if s.postgres {
		probe = "SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=current_schema() AND table_name='" + table + "' AND column_name='" + column + "'"
	}
	var exists int
	if err := tx.QueryRowContext(ctx, probe).Scan(&exists); err != nil {
		return err
	}
	if exists == 0 {
		return nil
	}
	_, err := tx.ExecContext(ctx, "ALTER TABLE "+table+" DROP COLUMN "+column)
	return err
}
