package store

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
)

// tokenHash is the stored form of an API token's plaintext.
func tokenHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func TestAPITokens(t *testing.T) {
	ctx := t.Context()
	db := groupStore(t)
	issue := func(tenant, token, name string, expires time.Time, scope ...string) api.APIToken {
		t.Helper()
		created, err := db.CreateAPIToken(ctx, api.APIToken{TenantID: tenant, Name: name, Scope: scope, ExpiresAt: expires}, tokenHash(token), tenant)
		if err != nil {
			t.Fatal(err)
		}
		return created
	}
	hour := time.Now().Add(time.Hour)
	ci := issue("alice", "heph_ci", "ci", hour, api.ScopeREST, api.ScopeMCP)
	reader := issue("alice", "heph_reader", "reader", hour, api.ScopeReadREST)
	bob := issue("bob", "heph_bob", "bob", hour, api.ScopeREST)
	for i, token := range []string{"heph_ci", "heph_reader", "heph_bob"} {
		want := []api.APIToken{ci, reader, bob}[i]
		got, err := db.APIToken(ctx, tokenHash(token))
		if err != nil || got.ID != want.ID || got.ID == "" || got.TenantID != want.TenantID || got.Name != want.Name ||
			!slices.Equal(got.Scope, want.Scope) || !got.ExpiresAt.Equal(want.ExpiresAt) || !got.CreatedAt.Equal(want.CreatedAt) {
			t.Fatalf("token %s = %+v, %v, want %+v", token, got, err, want)
		}
	}
	if _, err := db.APIToken(ctx, tokenHash("heph_unknown")); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("an unknown token resolved: %v", err)
	}

	// A tenant lists its own live tokens alone.
	aliceTokens, err := db.APITokens(ctx, "alice")
	if err != nil || len(aliceTokens) != 2 {
		t.Fatalf("tokens of alice = %+v, %v", aliceTokens, err)
	}
	for _, want := range []api.APIToken{ci, reader} {
		if !slices.ContainsFunc(aliceTokens, func(t api.APIToken) bool { return t.ID == want.ID }) {
			t.Fatalf("token %s missing from %+v", want.Name, aliceTokens)
		}
	}
	if others, err := db.APITokens(ctx, "carol"); err != nil || others == nil || len(others) != 0 {
		t.Fatalf("tokens of carol = %v, %v", others, err)
	}

	// A token of another tenant reads as missing to a revocation, and a spent token cannot
	// be revoked again.
	for _, caller := range []string{"bob", "carol"} {
		if err := db.RevokeAPIToken(ctx, caller, ci.ID, caller); !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("%s revoked alice's token: %v", caller, err)
		}
	}
	if _, err := db.APIToken(ctx, tokenHash("heph_ci")); err != nil {
		t.Fatalf("a refused revocation changed the token: %v", err)
	}
	if err := db.RevokeAPIToken(ctx, "alice", ci.ID, "alice"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.APIToken(ctx, tokenHash("heph_ci")); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("a revoked token resolved: %v", err)
	}
	if err := db.RevokeAPIToken(ctx, "alice", ci.ID, "alice"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("second revocation: %v", err)
	}

	// An expired token is as spent as a revoked one, and leaves the list with it.
	issue("alice", "heph_stale", "stale", time.Now().Add(-time.Second), api.ScopeREST)
	expiring := issue("alice", "heph_expiring", "expiring", hour, api.ScopeREST)
	if _, err := db.db.ExecContext(ctx, db.bind("UPDATE api_tokens SET expires_at=1 WHERE id=?"), expiring.ID); err != nil {
		t.Fatal(err)
	}
	for _, token := range []string{"heph_stale", "heph_expiring"} {
		if _, err := db.APIToken(ctx, tokenHash(token)); !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("expired token %s resolved: %v", token, err)
		}
	}
	// The next creation removes the spent rows: revoked, already expired and newly expired.
	issue("carol", "heph_fresh", "fresh", hour, api.ScopeMCP)
	if aliceTokens, err = db.APITokens(ctx, "alice"); err != nil || len(aliceTokens) != 1 || aliceTokens[0].ID != reader.ID {
		t.Fatalf("tokens of alice afterwards = %+v, %v", aliceTokens, err)
	}
	var rows int
	if err := db.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM api_tokens").Scan(&rows); err != nil || rows != 3 {
		t.Fatalf("api_tokens holds %d rows, want the three live tokens: %v", rows, err)
	}

	// The row of a live token carries its hash and metadata, and nothing of the token itself.
	var name, hash, scope, revoked string
	var expires, created int64
	if err := db.db.QueryRowContext(ctx, db.bind("SELECT name,token_hash,scope_json,expires_at,COALESCE(CAST(revoked_at AS TEXT),''),created_at FROM api_tokens WHERE id=?"), bob.ID).
		Scan(&name, &hash, &scope, &expires, &revoked, &created); err != nil {
		t.Fatal(err)
	}
	if hash != tokenHash("heph_bob") || name != "bob" || scope != `["rest"]` || revoked != "" || expires != hour.Unix() {
		t.Fatalf("stored row = %q %q %q %d %q %d", name, hash, scope, expires, revoked, created)
	}

	// Creation and revocation are audited without the token or its hash.
	entries, total, err := db.AuditPage(ctx, 100, 0, "")
	if err != nil || total != 7 {
		t.Fatalf("audit = %d entries, %v", total, err)
	}
	actions := map[string]int{}
	for _, e := range entries {
		actions[e.Action]++
		for _, token := range []string{"heph_ci", "heph_reader", "heph_bob", "heph_fresh", tokenHash("heph_bob")} {
			if strings.Contains(e.Detail, token) {
				t.Fatalf("audit entry %+v carries the token or its hash", e)
			}
		}
	}
	if actions["token.create"] != 6 || actions["token.revoke"] != 1 {
		t.Fatalf("audit actions = %v", actions)
	}
	if _, total, err := db.AuditPage(ctx, 100, 0, "heph_"); err != nil || total != 0 {
		t.Fatalf("audit search for the token prefix found %d entries, %v", total, err)
	}
}

// TestUpgradeAPITokens opens a database written before API tokens existed. Startup adds the
// table, and a token written after that is found by the next start.
func TestUpgradeAPITokens(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			dsn, rawDriver := filepath.Join(t.TempDir(), "tokens.db"), "sqlite"
			if driver == "postgres" {
				admin := os.Getenv("HEPH_TEST_POSTGRES_DSN")
				if admin == "" {
					t.Skip("requires PostgreSQL")
				}
				dsn, rawDriver = postgresDatabase(t, admin), "pgx"
			}
			ctx := t.Context()
			table := slices.IndexFunc(migrations, func(query string) bool { return strings.Contains(query, "api_tokens") })
			if table < 1 {
				t.Fatal("the api_tokens migration is missing")
			}
			raw, err := sql.Open(rawDriver, dsn)
			if err != nil {
				t.Fatal(err)
			}
			// Closes before the cleanup drops the database, however the test ends.
			t.Cleanup(func() { _ = raw.Close() })
			// The schema from before API tokens existed, with a tenant to own one.
			statements := append(slices.Clone(migrations[:table]), `INSERT INTO tenants (id,issuer,username,email,namespace,auth_source,status,role,created_at)
				VALUES ('alice','issuer','alice','','u-alice','local','active','member',1)`)
			for _, stmt := range statements {
				if _, err := raw.ExecContext(ctx, stmt); err != nil {
					t.Fatalf("%s: %v", stmt, err)
				}
			}
			if err := raw.Close(); err != nil {
				t.Fatal(err)
			}
			// Every store closes when its use ends: PostgreSQL refuses to drop the database of a test while a connection is open.
			open := func() *Store {
				db, err := Open(ctx, driver, dsn)
				if err != nil {
					t.Fatal(err)
				}
				return db
			}
			db := open()
			created, err := db.CreateAPIToken(ctx, api.APIToken{TenantID: "alice", Name: "ci", Scope: []string{api.ScopeREST, api.ScopeMCP},
				ExpiresAt: time.Now().Add(time.Hour)}, tokenHash("heph_ci"), "alice")
			if err != nil {
				t.Fatal(err)
			}
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}

			db = open()
			defer db.Close()
			got, err := db.APIToken(ctx, tokenHash("heph_ci"))
			if err != nil || got.ID != created.ID || got.TenantID != "alice" || got.Name != "ci" ||
				!slices.Equal(got.Scope, []string{api.ScopeREST, api.ScopeMCP}) || !got.ExpiresAt.Equal(created.ExpiresAt) {
				t.Fatalf("token after the second start = %+v, %v, want %+v", got, err, created)
			}
		})
	}
}
