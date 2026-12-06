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
