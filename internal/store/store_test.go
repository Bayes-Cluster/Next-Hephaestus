package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	"k8s.io/utils/ptr"
)

func TestMigrateExistingTenantAndPersistStorageOverrides(t *testing.T) {
	ctx := t.Context()
	dsn := filepath.Join(t.TempDir(), "store.db")
	legacy, err := sql.Open("sqlite", dsn)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := legacy.ExecContext(ctx, migrations[0]); err != nil {
		t.Fatal(err)
	}
	if _, err := legacy.ExecContext(ctx, `INSERT INTO tenants (id,issuer,username,email,namespace,auth_source,status,role,created_at)
		VALUES ('existing','issuer','alice','','u-alice','local','active','member',1)`); err != nil {
		t.Fatal(err)
	}
	if err := legacy.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := Open(ctx, "sqlite", dsn)
	if err != nil {
		t.Fatal(err)
	}
	before, err := db.Tenant(ctx, "existing")
	if err != nil || before.MaxStorage != "" || before.MaxVolumes != nil {
		t.Fatalf("existing tenant = %v, %v", before, err)
	}
	if len(before.AvatarSeed) != 32 || before.AvatarSource != "" || before.AvatarGiteaSynced {
		t.Fatalf("unexpected initial avatar: %+v", before.AvatarState)
	}
	if _, err := db.FinalizeAvatar(ctx, before.ID, "notionists", "first-image"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.FinalizeAvatar(ctx, before.ID, "gravatar", "second-image"); err != ErrAvatarConflict {
		t.Fatalf("changing the locked source: %v", err)
	}
	if _, err := db.FinalizeAvatar(ctx, before.ID, "notionists", "second-image"); err != nil {
		t.Fatal(err)
	}
	var uploads int
	for range 2 {
		if err := db.SyncAvatar(ctx, before.ID, func(_ api.AdminTenantInfo, image string) error {
			uploads++
			if image != "first-image" {
				t.Fatalf("sync used replacement image %q", image)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	if uploads != 1 {
		t.Fatalf("uploads = %d", uploads)
	}
	if _, err := db.Patch(ctx, "existing", api.TenantPatch{MaxStorage: ptr.To("5Gi"), MaxVolumes: ptr.To(0)}, "admin"); err != nil {
		t.Fatal(err)
	}
	override, err := db.Patch(ctx, "existing", api.TenantPatch{AllowedDatasets: ptr.To([]string{})}, "admin")
	if err != nil || !override.DatasetsOverridden || len(override.AllowedDatasets) != 0 {
		t.Fatalf("explicit empty dataset override = %+v, %v", override, err)
	}
	unchanged, err := db.Patch(ctx, "existing", api.TenantPatch{Cohort: ptr.To("test")}, "admin")
	if err != nil || !unchanged.DatasetsOverridden {
		t.Fatalf("unrelated update = %+v, %v", unchanged, err)
	}
	if _, err := db.Patch(ctx, "existing", api.TenantPatch{ResetAllowedDatasets: true}, "admin"); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = Open(ctx, "sqlite", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	after, err := db.Tenant(ctx, "existing")
	if after.DatasetsOverridden {
		t.Fatal("dataset override persisted after reset")
	}
	if err != nil || after.MaxStorage != "5Gi" || after.MaxVolumes == nil || *after.MaxVolumes != 0 {
		t.Fatalf("patched tenant = %v, %v", after, err)
	}
	if after.AvatarSeed != before.AvatarSeed || after.AvatarSource != "notionists" || !after.AvatarGiteaSynced {
		t.Fatalf("avatar after reopen: %+v", after.AvatarState)
	}
}

func TestSQLiteIdentityAndMetering(t *testing.T) {
	ctx := context.Background()
	dsn := filepath.Join(t.TempDir(), "store.db")
	db, err := Open(ctx, "sqlite", dsn)
	if err != nil {
		t.Fatal(err)
	}
	first, err := db.UpsertIdentity(ctx, api.UserInfo{Issuer: "issuer", Subject: "1", Username: "alice"}, false, false, nil)
	if err != nil || first.Status != "pending_approval" {
		t.Fatal(first, err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = Open(ctx, "sqlite", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	current, err := db.UpsertIdentity(ctx, api.UserInfo{Issuer: "issuer", Subject: "1", Username: "renamed"}, true, true, nil)
	if err != nil || current.ID != first.ID || current.Namespace != first.Namespace || current.Status != first.Status || current.Role != "member" {
		t.Fatal(current, err)
	}
	if len(first.AvatarSeed) != 32 || current.AvatarSeed != first.AvatarSeed {
		t.Fatalf("identity upsert changed avatar seed %q to %q", first.AvatarSeed, current.AvatarSeed)
	}
	b := api.UsageBucket{WorkloadUID: "pod", BucketStart: time.Now().UTC().Truncate(time.Minute), CostMicros: 100}
	for range 2 {
		if err := db.Meter(ctx, first.ID, b, true); err != nil {
			t.Fatal(err)
		}
	}
	current, err = db.Tenant(ctx, first.ID)
	if err != nil || current.BalanceMicros != -100 || current.BillingState != "warning" {
		t.Fatal(current, err)
	}
	if _, err := db.AdvanceArrears(ctx, b.BucketStart.Add(time.Minute), 0); err != nil {
		t.Fatal(err)
	}
	current, _ = db.Tenant(ctx, first.ID)
	if current.BillingState != "suspended" {
		t.Fatal(current)
	}
	if _, err := db.Credit(ctx, first.ID, "grant", 100, "", "admin"); err != nil {
		t.Fatal(err)
	}
	current, _ = db.Tenant(ctx, first.ID)
	if current.BillingState != "normal" || current.BalanceMicros != 0 {
		t.Fatal(current)
	}
}

func TestVerifiedIdentityClaimsPreprovisionedTenant(t *testing.T) {
	db, err := Open(t.Context(), "sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	before, err := db.Preprovision(t.Context(), api.AdminTenantInfo{
		Issuer: "issuer", Username: "alice", Email: "alice@example.com", Namespace: "u-alice", Role: "admin",
	}, 125, "operator")
	if err != nil {
		t.Fatal(err)
	}
	user := api.UserInfo{Issuer: "issuer", Subject: "unverified", Username: "alice", Email: "alice@example.com"}
	other, err := db.UpsertIdentity(t.Context(), user, false, false, nil)
	if err != nil || other.ID == before.ID || other.Role != "member" {
		t.Fatal(other, err)
	}
	user.Subject, user.EmailVerified = "verified", true
	claimed, err := db.UpsertIdentity(t.Context(), user, false, false, nil)
	if err != nil || claimed.ID != before.ID || claimed.Namespace != "u-alice" || claimed.Role != "admin" || claimed.BalanceMicros != 125 {
		t.Fatal(claimed, err)
	}
}
