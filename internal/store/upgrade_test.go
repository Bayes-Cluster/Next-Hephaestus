package store

import (
	"database/sql"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	"k8s.io/utils/ptr"
)

// Schema from b7c7604, before billing belonged to groups.
var baselineSchema = []string{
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
	`CREATE TABLE IF NOT EXISTS groups (id TEXT PRIMARY KEY)`,
	`CREATE TABLE IF NOT EXISTS group_members (
		group_id TEXT NOT NULL REFERENCES groups(id),
		tenant_id TEXT NOT NULL REFERENCES tenants(id),
		role TEXT NOT NULL CHECK (role IN ('admin','member')),
		PRIMARY KEY (tenant_id,group_id)
	)`,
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
  name TEXT PRIMARY KEY, description TEXT NOT NULL, local_queue TEXT NOT NULL, cpu TEXT NOT NULL,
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
}

func TestUpgradeGroupBilling(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			dsn := filepath.Join(t.TempDir(), "baseline.db")
			sqlDriver := driver
			if driver == "postgres" {
				admin := os.Getenv("HEPH_TEST_POSTGRES_DSN")
				if admin == "" {
					t.Skip("requires PostgreSQL")
				}
				dsn = postgresDatabase(t, admin)
				sqlDriver = "pgx"
			}
			ctx := t.Context()
			raw, err := sql.Open(sqlDriver, dsn)
			if err != nil {
				t.Fatal(err)
			}
			defer raw.Close()
			for _, stmt := range append(append([]string{}, baselineSchema...),
				"ALTER TABLE tenants ADD COLUMN default_group_id TEXT REFERENCES groups(id)",
				"CREATE TABLE schema_migrations (name TEXT PRIMARY KEY)",
				"INSERT INTO schema_migrations VALUES ('tenant-default-group')",
				"INSERT INTO groups VALUES ('lab')",
				"INSERT INTO tenants (id,issuer,username,email,namespace,auth_source,status,role,balance_micros,created_at,default_group_id) VALUES ('alice','issuer','alice','','u-alice','local','active','member',100,1,'lab')",
				"INSERT INTO group_members VALUES ('lab','alice','member')",
				"INSERT INTO billing_orders VALUES ('one','alice','fixture','paid',100,'paid',1,2),('two','alice','fixture','pending',25,'pending',3,NULL)",
				"INSERT INTO ledger_entries VALUES ('entry','alice','topup',100,100,'one','','fixture',2)",
				"INSERT INTO usage_buckets VALUES ('bucket','alice','u-alice','pod','devpod','dev','cpu',1,100,100,0,0,0)",
			) {
				if _, err := raw.ExecContext(ctx, stmt); err != nil {
					t.Fatalf("%s: %v", stmt, err)
				}
			}
			for range 2 {
				db, err := Open(ctx, driver, dsn)
				if err != nil {
					t.Fatal(err)
				}
				defer db.Close()
				if err := db.Settle(ctx, "fixture", "paid", "lab", 100); err != nil {
					t.Fatal(err)
				}
				if err := db.Settle(ctx, "fixture", "pending", "lab", 25); err != nil {
					t.Fatal(err)
				}
				g, err := db.SelectGroup(ctx, "alice", "")
				// A group converted from tenant billing keeps its ID and is first shown by it.
				if err != nil || g.BalanceMicros != 125 || g.ID != "lab" || g.DisplayName != "lab" || g.Description != "" {
					t.Fatalf("group = %+v, %v", g, err)
				}
				entries, n, err := db.Ledger(ctx, "lab", 10, 0)
				if err != nil || n != 2 || len(entries) != 2 || entries[0].BalanceAfterMicros != 125 || entries[1].ID != "entry" {
					t.Fatalf("ledger = %+v, %d, %v", entries, n, err)
				}
				var count int
				if err := db.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM usage_buckets WHERE group_id='lab' AND tenant_id='alice' AND id='bucket'").Scan(&count); err != nil || count != 1 {
					t.Fatalf("usage = %d, %v", count, err)
				}
				db.Close()
			}
		})
	}
}

// TestUpgradeArtifactMetadata opens a registry written before artifacts carried a description
// and tags. Its records list, read and take metadata like any other.
func TestUpgradeArtifactMetadata(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			dsn, rawDriver := filepath.Join(t.TempDir(), "registry.db"), "sqlite"
			if driver == "postgres" {
				admin := os.Getenv("HEPH_TEST_POSTGRES_DSN")
				if admin == "" {
					t.Skip("requires PostgreSQL")
				}
				dsn, rawDriver = postgresDatabase(t, admin), "pgx"
			}
			ctx := t.Context()
			// Every store opened here closes when the test returns, before its cleanups run:
			// PostgreSQL refuses to drop the database of a test while a connection is open.
			var stores []*Store
			defer func() {
				for _, db := range stores {
					_ = db.Close()
				}
			}()
			open := func() *Store {
				db, err := Open(ctx, driver, dsn)
				if err != nil {
					t.Fatal(err)
				}
				stores = append(stores, db)
				return db
			}
			db := open()
			owner, err := db.UpsertIdentity(ctx, api.UserInfo{Issuer: "test", Subject: "alice", Username: "alice"}, true, false, nil)
			if err != nil {
				t.Fatal(err)
			}
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			// Put the registry back to the schema the metadata columns came from.
			raw, err := sql.Open(rawDriver, dsn)
			if err != nil {
				t.Fatal(err)
			}
			defer raw.Close()
			for _, stmt := range []string{
				"ALTER TABLE artifacts DROP COLUMN description",
				"ALTER TABLE artifacts DROP COLUMN tags_json",
				"DELETE FROM schema_migrations WHERE name='artifact-metadata'",
				"INSERT INTO artifacts (id,tenant_id,owner,name,type) VALUES ('old','" + owner.ID + "','alice','legacy','dataset')",
				"INSERT INTO artifact_versions (id,artifact_id,version,status) VALUES ('old-v1','old',1,'approved'),('old-v2','old',2,'private')",
			} {
				if _, err := raw.ExecContext(ctx, stmt); err != nil {
					t.Fatalf("%s: %v", stmt, err)
				}
			}
			opt := api.ArtifactListOptions{Tag: "legacy", Limit: 10}
			// Opening migrates the old records in place.
			db = open()
			if page, total, err := db.Artifacts(ctx, owner.ID, "", opt); err != nil || total != 0 || len(page) != 0 {
				t.Fatalf("an untagged record answered a tag search: %+v, %d, %v", page, total, err)
			}
			if page, total, err := db.Artifacts(ctx, owner.ID, "", api.ArtifactListOptions{Visibility: api.ArtifactPublic, Limit: 10}); err != nil ||
				total != 1 || len(page) != 1 || page[0].Description != "" || page[0].Tags == nil || len(page[0].Tags) != 0 ||
				len(page[0].Versions) != 2 {
				t.Fatalf("old record = %+v, %d, %v", page, total, err)
			}
			a, err := db.UpdateArtifact(ctx, owner.ID, "old", api.ArtifactPatch{Description: ptr.To("Recorded before tags existed"), Tags: []string{"legacy"}})
			if err != nil || a.Description != "Recorded before tags existed" || !slices.Equal(a.Tags, []string{"legacy"}) {
				t.Fatalf("updated old record = %+v, %v", a, err)
			}
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			// Opening again neither repeats the upgrade nor loses what it wrote.
			db = open()
			if page, total, err := db.Artifacts(ctx, owner.ID, "", opt); err != nil || total != 1 || len(page) != 1 ||
				page[0].Description != "Recorded before tags existed" || !slices.Equal(page[0].Tags, []string{"legacy"}) {
				t.Fatalf("reopened record = %+v, %d, %v", page, total, err)
			}
		})
	}
}
