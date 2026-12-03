package store

import (
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
)

func TestGroupMembershipSelection(t *testing.T) {
	ctx := t.Context()
	db, err := Open(ctx, "sqlite", filepath.Join(t.TempDir(), "groups.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	_, err = db.db.ExecContext(ctx, `INSERT INTO tenants (id,issuer,username,email,namespace,auth_source,status,role,created_at)
		VALUES ('alice','issuer','alice','','u-alice','local','active','member',1)`)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"lab", "research", "private"} {
		if err := db.CreateGroup(ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.SetGroupMember(ctx, "lab", "alice", "admin"); err != nil {
		t.Fatal(err)
	}
	if err := db.SetGroupMember(ctx, "research", "alice", "member"); err != nil {
		t.Fatal(err)
	}
	if err := db.SetGroupMember(ctx, "private", "alice", "owner"); err == nil {
		t.Fatal("invalid role accepted")
	}
	groups, err := db.GroupsForTenant(ctx, "alice")
	if err != nil || len(groups) != 2 || groups[0].Role != "admin" || groups[1].Role != "member" {
		t.Fatalf("memberships = %+v, %v", groups, err)
	}
	if err := db.SetDefaultGroup(ctx, "alice", "lab"); err != nil {
		t.Fatal(err)
	}
	if err := db.SetDefaultGroup(ctx, "alice", "private"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("nonmember default: %v", err)
	}
	for selected, want := range map[string]string{"": "lab", "research": "research"} {
		group, err := db.ResolveGroup(ctx, "alice", selected)
		if err != nil || group.ID != want {
			t.Fatalf("selection %q = %+v, %v", selected, group, err)
		}
	}
	if _, err := db.ResolveGroup(ctx, "alice", "private"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("nonmember selection: %v", err)
	}
	if err := db.RemoveGroupMember(ctx, "lab", "alice"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ResolveGroup(ctx, "alice", ""); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("revoked default: %v", err)
	}
}
