package store

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
)

// legacyImportRows installs the artifact_imports shape the sentinels came from, with one row
// per state. The raw connection speaks the driver's own dialect, so the statements use the
// driver's placeholders and nothing SQLite-specific.
func legacyImportRows(t *testing.T, raw *sql.DB, driver, tenant string, withRecovery bool, versions []api.ArtifactVersion) {
	t.Helper()
	old := `CREATE TABLE artifact_imports (
		version_id TEXT PRIMARY KEY REFERENCES artifact_versions(id), tenant_id TEXT NOT NULL REFERENCES tenants(id),
		group_id TEXT NOT NULL, source TEXT NOT NULL, job_uid TEXT NOT NULL, idempotency_key TEXT NOT NULL,
		status TEXT NOT NULL CHECK (status IN ('importing','imported','failed')), error TEXT NOT NULL DEFAULT '',
		created_at BIGINT NOT NULL`
	if withRecovery {
		old += `, recovery_until BIGINT NOT NULL DEFAULT 0`
	}
	old += `, UNIQUE (tenant_id,idempotency_key))`
	for _, stmt := range []string{"DROP TABLE artifact_imports", old} {
		if _, err := raw.Exec(stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	placeholder := func(n int) string {
		if driver == "postgres" {
			return fmt.Sprintf("$%d", n)
		}
		return "?"
	}
	insert := func(version int, source, key, status string, recovery int) {
		t.Helper()
		if !withRecovery && version == 3 {
			// A paused recovery cannot be expressed without the column; the with-recovery
			// variant covers it.
			return
		}
		stmt := `INSERT INTO artifact_imports
			(version_id,tenant_id,group_id,source,job_uid,idempotency_key,status,error,created_at` +
			map[bool]string{true: ",recovery_until", false: ""}[withRecovery] + `)
			VALUES (` + placeholder(1) + `,` + placeholder(2) + `,` + placeholder(3) + `,` + placeholder(4) + `,` +
			placeholder(5) + `,` + placeholder(6) + `,` + placeholder(7) + `,'',1000` +
			map[bool]string{true: "," + placeholder(8), false: ""}[withRecovery] + `)`
		args := []any{versions[version-1].ID, tenant, "lab", source, "", key, status}
		if withRecovery {
			args = append(args, recovery)
		}
		if _, err := raw.Exec(stmt, args...); err != nil {
			t.Fatalf("row %d: %v", version, err)
		}
	}
	// The five states plus an imported one. The save's client-chosen key starts with the upload
	// prefix, but its workspace source makes it a manual import.
	insert(1, "archive-pending", "upload:one", "importing", 0)
	insert(2, `archive:{"upload":"two"}`, "upload:two", "importing", 0)
	insert(3, `archive:{"upload":"three"}`, "upload:three", "importing", -1)
	insert(4, `archive:{"upload":"four"}`, "upload:four", "failed", 0)
	insert(5, "workspace:sub", "upload:job-save", "failed", 0)
	insert(6, `archive:{"upload":"six"}`, "upload:six", "imported", 0)
}

// The import-states rebuild maps every sentinel row to its explicit phase and origin, and the
// reopened database boots again.
func TestUpgradeArtifactImportStates(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		for _, withRecovery := range []bool{true, false} {
			name := driver
			if !withRecovery {
				name += "/before-archive-recovery"
			}
			t.Run(name, func(t *testing.T) {
				dsn := filepath.Join(t.TempDir(), "imports.db")
				if driver == "postgres" {
					admin := os.Getenv("HEPH_TEST_POSTGRES_DSN")
					if admin == "" {
						t.Skip("requires PostgreSQL")
					}
					dsn = postgresDatabase(t, admin)
				}
				ctx := t.Context()
				open := func() *Store {
					db, err := Open(ctx, driver, dsn)
					if err != nil {
						t.Fatal(err)
					}
					return db
				}
				db := open()
				alice, err := db.UpsertIdentity(ctx, api.UserInfo{Issuer: "test", Subject: "alice", Username: "alice"}, true, false, nil)
				if err != nil {
					t.Fatal(err)
				}
				_, first, err := db.CreateArtifact(ctx, alice.ID, alice.ID, "dataset", "states", "", nil)
				if err != nil {
					t.Fatal(err)
				}
				versions := []api.ArtifactVersion{first}
				for range 5 {
					v, err := db.AddArtifactVersion(ctx, alice.ID, first.ArtifactID)
					if err != nil {
						t.Fatal(err)
					}
					versions = append(versions, v)
				}
				if err := db.Close(); err != nil {
					t.Fatal(err)
				}
				raw, err := sql.Open(map[string]string{"sqlite": "sqlite", "postgres": "pgx"}[driver], dsn)
				if err != nil {
					t.Fatal(err)
				}
				// Closing the raw connection must happen even when the fixture fails mid-way: a
				// left-open connection blocks the PostgreSQL test database's cleanup.
				defer raw.Close()
				legacyImportRows(t, raw, driver, alice.ID, withRecovery, versions)
				if err := raw.Close(); err != nil {
					t.Fatal(err)
				}

				// Two boots: the rebuild runs once, and the second boot must not fail on it.
				for range 2 {
					db = open()
					if err := db.Close(); err != nil {
						t.Fatal(err)
					}
				}
				db = open()
				defer db.Close()
				want := map[int]string{1: "awaiting_upload", 2: "importing", 4: "failed", 5: "failed", 6: "imported"}
				if withRecovery {
					want[3] = "recovery_paused"
				}
				for version, phase := range want {
					v, err := db.PrivateArtifactVersion(ctx, alice.ID, first.ArtifactID, version)
					if err != nil || v.Import == nil || v.Import.Status != phase {
						t.Fatalf("version %d = %+v, %v, want import %s", version, v.Import, err, phase)
					}
					if retry := v.Import.CanRetryArchive; retry != (version == 4) {
						t.Fatalf("version %d can_retry_archive = %v", version, retry)
					}
				}
				imports, err := db.ArtifactImports(ctx)
				if err != nil || len(imports) != 1 || imports[0].ID != versions[1].ID {
					t.Fatalf("importing set = %+v, %v", imports, err)
				}
			})
		}
	}
}
