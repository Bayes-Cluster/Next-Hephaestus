package store

import (
	"path/filepath"
	"testing"

	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	"k8s.io/utils/ptr"
)

func TestUpsertIdentityOnlyRaisesRoleAndStatus(t *testing.T) {
	ctx := t.Context()
	db, err := Open(ctx, "sqlite", filepath.Join(t.TempDir(), "store.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	// A first login without the admin flag lands as a pending member.
	alice, err := db.UpsertIdentity(ctx, api.UserInfo{Issuer: "issuer", Subject: "alice", Username: "alice"}, false, false, nil)
	if err != nil || alice.Role != "member" || alice.Status != "pending_approval" {
		t.Fatalf("first login = %q/%q, %v", alice.Role, alice.Status, err)
	}
	// A second unlisted login exercises the UPDATE path with both flags
	// false and must leave the pending member untouched.
	alice, err = db.UpsertIdentity(ctx, api.UserInfo{Issuer: "issuer", Subject: "alice", Username: "alice"}, false, false, nil)
	if err != nil || alice.Role != "member" || alice.Status != "pending_approval" {
		t.Fatalf("pending re-login = %q/%q, %v", alice.Role, alice.Status, err)
	}
	// A later login that matches the admin lists raises both at once.
	alice, err = db.UpsertIdentity(ctx, api.UserInfo{Issuer: "issuer", Subject: "alice", Username: "alice"}, false, true, nil)
	if err != nil || alice.Role != "admin" || alice.Status != "active" {
		t.Fatalf("listed login = %q/%q, %v", alice.Role, alice.Status, err)
	}
	// A login without the admin flag never lowers role or status.
	alice, err = db.UpsertIdentity(ctx, api.UserInfo{Issuer: "issuer", Subject: "alice", Username: "alice"}, false, false, nil)
	if err != nil || alice.Role != "admin" || alice.Status != "active" {
		t.Fatalf("unlisted login = %q/%q, %v", alice.Role, alice.Status, err)
	}

	// A suspension is never lifted by configuration.
	bob, err := db.UpsertIdentity(ctx, api.UserInfo{Issuer: "issuer", Subject: "bob", Username: "bob"}, true, false, nil)
	if err != nil || bob.Status != "active" {
		t.Fatalf("bob login = %+v, %v", bob, err)
	}
	if _, err := db.Patch(ctx, bob.ID, api.TenantPatch{Status: ptr.To("suspended")}, "admin"); err != nil {
		t.Fatal(err)
	}
	bob, err = db.UpsertIdentity(ctx, api.UserInfo{Issuer: "issuer", Subject: "bob", Username: "bob"}, true, true, nil)
	if err != nil || bob.Status != "suspended" {
		t.Fatalf("suspended login = %+v, %v", bob, err)
	}
}
