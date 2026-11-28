package store

var migrations = []string{
	`CREATE TABLE IF NOT EXISTS tenants (
  id TEXT PRIMARY KEY, issuer TEXT NOT NULL, subject TEXT,
  username TEXT NOT NULL, email TEXT NOT NULL, namespace TEXT NOT NULL UNIQUE,
  auth_source TEXT NOT NULL, gitea_source_id BIGINT NOT NULL DEFAULT 0,
  status TEXT NOT NULL, role TEXT NOT NULL, cluster_queue TEXT NOT NULL DEFAULT '',
  cohort TEXT NOT NULL DEFAULT '', allowed_datasets TEXT NOT NULL DEFAULT 'null',
  isolation_profile TEXT NOT NULL DEFAULT '', billing_state TEXT NOT NULL DEFAULT 'normal',
  balance_micros BIGINT NOT NULL DEFAULT 0, warning_since BIGINT,
  created_at BIGINT NOT NULL, last_seen_at BIGINT, UNIQUE (issuer,subject)
 )`,
	`CREATE UNIQUE INDEX IF NOT EXISTS tenants_preprovision ON tenants (issuer,username) WHERE subject IS NULL`,
	`CREATE TABLE IF NOT EXISTS sessions (
  token_hash TEXT PRIMARY KEY, tenant_id TEXT NOT NULL REFERENCES tenants(id),
  groups_json TEXT NOT NULL, expires_at BIGINT NOT NULL
 )`,
	`CREATE INDEX IF NOT EXISTS sessions_expires ON sessions (expires_at)`,
	`CREATE TABLE IF NOT EXISTS usage_buckets (
  id TEXT PRIMARY KEY, tenant_id TEXT NOT NULL REFERENCES tenants(id), namespace TEXT NOT NULL,
  workload_uid TEXT NOT NULL, workload_kind TEXT NOT NULL, workload_name TEXT NOT NULL, flavor TEXT NOT NULL,
  bucket_start BIGINT NOT NULL, cpu_millis BIGINT NOT NULL, memory_mib BIGINT NOT NULL,
  vgpu_fraction DOUBLE PRECISION NOT NULL, storage_gib DOUBLE PRECISION NOT NULL,
  cost_micros BIGINT NOT NULL, UNIQUE (workload_uid,bucket_start)
 )`,
	`CREATE INDEX IF NOT EXISTS usage_tenant_time ON usage_buckets (tenant_id,bucket_start)`,
	`CREATE TABLE IF NOT EXISTS ledger_entries (
  id TEXT PRIMARY KEY, tenant_id TEXT NOT NULL REFERENCES tenants(id), entry_type TEXT NOT NULL,
  amount_micros BIGINT NOT NULL, balance_after_micros BIGINT NOT NULL, reference_id TEXT NOT NULL,
  note TEXT NOT NULL, created_by TEXT NOT NULL, created_at BIGINT NOT NULL
 )`,
	`CREATE INDEX IF NOT EXISTS ledger_tenant_time ON ledger_entries (tenant_id,created_at)`,
	`CREATE TABLE IF NOT EXISTS billing_orders (
  id TEXT PRIMARY KEY, tenant_id TEXT NOT NULL REFERENCES tenants(id), provider TEXT NOT NULL,
  external_id TEXT NOT NULL, amount_micros BIGINT NOT NULL, status TEXT NOT NULL,
  created_at BIGINT NOT NULL, paid_at BIGINT, UNIQUE (provider,external_id)
 )`,
	`CREATE TABLE IF NOT EXISTS audit_logs (
  id TEXT PRIMARY KEY, actor TEXT NOT NULL, action TEXT NOT NULL, target TEXT NOT NULL,
  detail_json TEXT NOT NULL, created_at BIGINT NOT NULL
 )`,
}
