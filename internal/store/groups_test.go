package store

import (
	"database/sql"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
)

func groupStore(t *testing.T) *Store {
	t.Helper()
	ctx := t.Context()
	db, err := Open(ctx, "sqlite", filepath.Join(t.TempDir(), "groups.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	for _, id := range []string{"alice", "bob"} {
		if _, err := db.db.ExecContext(ctx, `INSERT INTO tenants (id,issuer,username,email,namespace,auth_source,status,role,created_at)
			VALUES (?,'issuer',?,'','u-'||?,'local','active','member',1)`, id, id, id); err != nil {
			t.Fatal(err)
		}
	}
	return db
}

func TestGroupMembershipSelection(t *testing.T) {
	ctx := t.Context()
	db := groupStore(t)
	for _, id := range []string{"lab", "research", "private", strings.Repeat("a", 60)} {
		if err := db.CreateGroup(ctx, id, "admin"); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.SetGroupMember(ctx, "lab", "alice", "admin", "admin"); err != nil {
		t.Fatal(err)
	}
	if err := db.SetGroupMember(ctx, "research", "alice", "member", "admin"); err != nil {
		t.Fatal(err)
	}
	if err := db.SetGroupMember(ctx, "private", "alice", "owner", "admin"); err == nil {
		t.Fatal("invalid role accepted")
	}
	memberships, err := db.GroupsForTenant(ctx, "alice")
	want := []api.GroupMembership{{ID: "lab", Role: "admin"}, {ID: "research", Role: "member"}}
	if err != nil || !reflect.DeepEqual(memberships, want) {
		t.Fatalf("memberships = %+v, %v", memberships, err)
	}
	if err := db.SetDefaultGroup(ctx, "alice", "lab"); err != nil {
		t.Fatal(err)
	}
	if err := db.SetDefaultGroup(ctx, "alice", "private"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("nonmember default: %v", err)
	}
	want[0].Default = true
	if memberships, err = db.GroupsForTenant(ctx, "alice"); err != nil || !reflect.DeepEqual(memberships, want) {
		t.Fatalf("memberships with default = %+v, %v", memberships, err)
	}
	for selected, expected := range map[string]api.GroupMembership{"": want[0], "research": want[1]} {
		group, err := db.ResolveGroup(ctx, "alice", selected)
		if err != nil || group != expected {
			t.Fatalf("selection %q = %+v, %v", selected, group, err)
		}
	}
	if _, err := db.ResolveGroup(ctx, "alice", "private"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("nonmember selection: %v", err)
	}
	if err := db.RemoveGroupMember(ctx, "lab", "alice", "lead"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ResolveGroup(ctx, "alice", ""); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("revoked default: %v", err)
	}
}

func TestGroupMembershipAdministration(t *testing.T) {
	ctx := t.Context()
	db := groupStore(t)
	if err := db.CreateGroup(ctx, "lab", "admin"); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"", "Bad", strings.Repeat("a", 61), "lab"} {
		code := "INVALID_ARGUMENT"
		if id == "lab" {
			code = "ALREADY_EXISTS"
		}
		var detail api.Error
		if err := db.CreateGroup(ctx, id, "admin"); !errors.As(err, &detail) || detail.Code != code {
			t.Fatalf("create group %q = %v, want %s", id, err, code)
		}
	}
	if err := db.CreateGroup(ctx, "empty", "admin"); err != nil {
		t.Fatal(err)
	}
	// Bob joined before Alice and must still be listed after her.
	for _, member := range [][3]string{{"lab", "bob", "member"}, {"lab", "alice", "admin"}} {
		if err := db.SetGroupMember(ctx, member[0], member[1], member[2], "admin"); err != nil {
			t.Fatal(err)
		}
	}
	for _, ref := range [][2]string{{"lab", "ghost"}, {"ghost", "alice"}} {
		if err := db.SetGroupMember(ctx, ref[0], ref[1], "member", "admin"); !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("unknown group or tenant %v accepted: %v", ref, err)
		}
	}
	alice := api.GroupMember{TenantID: "alice", Username: "alice", Role: "admin"}
	bob := api.GroupMember{TenantID: "bob", Username: "bob", Role: "member"}
	want := []api.Group{
		{ID: "empty", Members: []api.GroupMember{}},
		{ID: "lab", Members: []api.GroupMember{alice, bob}},
	}
	if groups, err := db.Groups(ctx, ""); err != nil || !reflect.DeepEqual(groups, want) {
		t.Fatalf("groups = %+v, %v", groups, err)
	}
	if group, err := db.Groups(ctx, "lab"); err != nil || !reflect.DeepEqual(group, want[1:]) {
		t.Fatalf("lab = %+v, %v", group, err)
	}
	if _, err := db.Groups(ctx, "ghost"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("unknown group: %v", err)
	}
	if err := db.SetGroupMember(ctx, "lab", "bob", "admin", "lead"); err != nil {
		t.Fatal(err)
	}
	if err := db.RemoveGroupMember(ctx, "lab", "bob", "lead"); err != nil {
		t.Fatal(err)
	}
	if err := db.RemoveGroupMember(ctx, "lab", "bob", "lead"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("missing membership removal: %v", err)
	}
	want[1].Members = []api.GroupMember{alice}
	if group, err := db.Groups(ctx, "lab"); err != nil || !reflect.DeepEqual(group, want[1:]) {
		t.Fatalf("lab after removal = %+v, %v", group, err)
	}
	// Audit pages order same-second entries by random ID, so compare as a set.
	type key struct{ Actor, Action, Target, Detail string }
	audit := map[key]bool{}
	entries, total, err := db.AuditPage(ctx, 100, 0, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		audit[key{entry.Actor, entry.Action, entry.Target, entry.Detail}] = true
	}
	expected := map[key]bool{
		{"lead", "group.member.remove", "lab", `{"tenant_id":"bob"}`}:                true,
		{"lead", "group.member.set", "lab", `{"tenant_id":"bob","role":"admin"}`}:    true,
		{"admin", "group.member.set", "lab", `{"tenant_id":"alice","role":"admin"}`}: true,
		{"admin", "group.member.set", "lab", `{"tenant_id":"bob","role":"member"}`}:  true,
		{"admin", "group.create", "empty", "{}"}:                                     true,
		{"admin", "group.create", "lab", "{}"}:                                       true,
	}
	if total != len(expected) || !reflect.DeepEqual(audit, expected) {
		t.Fatalf("audit = %v, total = %d", audit, total)
	}
}
