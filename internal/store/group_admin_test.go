package store

import (
	"database/sql"
	"errors"
	"testing"

	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
)

// suspendTenant flips one of the seeded tenants to a status.
func suspendTenant(t *testing.T, db *Store, id, status string) {
	t.Helper()
	if _, err := db.db.Exec(db.bind("UPDATE tenants SET status=? WHERE id=?"), status, id); err != nil {
		t.Fatal(err)
	}
}

func conflictOf(err error) (api.Error, bool) {
	conflict, ok := err.(api.Error)
	return conflict, ok && conflict.Code == "CONFLICT"
}

func TestGroupLastAdmin(t *testing.T) {
	ctx := t.Context()
	db := groupStore(t)
	platform := api.UserInfo{Username: "admin", Role: "admin"}
	alice := api.UserInfo{TenantID: "alice", Username: "alice"}
	bob := api.UserInfo{TenantID: "bob", Username: "bob"}
	if _, err := db.CreateGroup(ctx, api.CreateGroupRequest{DisplayName: "lab"}, "admin"); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"alice", "bob"} {
		if err := db.SetGroupMember(ctx, platform, "lab", id, "admin"); err != nil {
			t.Fatal(err)
		}
	}
	// Two administrators demote themselves: the first succeeds, the second is refused.
	if err := db.SetGroupMember(ctx, alice, "lab", "alice", "member"); err != nil {
		t.Fatal(err)
	}
	if _, ok := conflictOf(db.SetGroupMember(ctx, bob, "lab", "bob", "member")); !ok {
		t.Fatal("second self-demotion was accepted")
	}
	// A change that does not touch the last administrator stays allowed.
	if err := db.SetGroupMember(ctx, platform, "lab", "bob", "admin"); err != nil {
		t.Fatal(err)
	}
	if err := db.SetGroupMember(ctx, platform, "lab", "alice", "member"); err != nil {
		t.Fatal(err)
	}
	// Removing the sole active administrator with another member remaining is refused,
	// platform administrators included.
	if _, ok := conflictOf(db.RemoveGroupMember(ctx, platform, "lab", "bob")); !ok {
		t.Fatal("remove sole admin was accepted")
	}
	// A sole member can always leave, because an empty group can be deleted.
	if _, err := db.CreateGroup(ctx, api.CreateGroupRequest{DisplayName: "solo"}, "admin"); err != nil {
		t.Fatal(err)
	}
	if err := db.SetGroupMember(ctx, platform, "solo", "carol", "admin"); err != nil {
		t.Fatal(err)
	}
	if err := db.RemoveGroupMember(ctx, api.UserInfo{TenantID: "carol", Username: "carol"}, "solo", "carol"); err != nil {
		t.Fatalf("sole member removal = %v", err)
	}
}

func TestGroupLastAdminSuspendedRow(t *testing.T) {
	ctx := t.Context()
	db := groupStore(t)
	platform := api.UserInfo{Username: "admin", Role: "admin"}
	alice := api.UserInfo{TenantID: "alice", Username: "alice"}
	if _, err := db.CreateGroup(ctx, api.CreateGroupRequest{DisplayName: "lab"}, "admin"); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"alice", "bob"} {
		if err := db.SetGroupMember(ctx, platform, "lab", id, "admin"); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.SetGroupMember(ctx, platform, "lab", "carol", "member"); err != nil {
		t.Fatal(err)
	}
	suspendTenant(t, db, "bob", "suspended")
	// The active administrator cannot leave: the only other admin row is suspended.
	if _, ok := conflictOf(db.RemoveGroupMember(ctx, alice, "lab", "alice")); !ok {
		t.Fatal("remove sole active admin was accepted")
	}
	// Changing or removing an existing membership of a suspended tenant stays with the
	// administrator: a demotion and a removal are allowed.
	if err := db.SetGroupMember(ctx, alice, "lab", "bob", "member"); err != nil {
		t.Fatalf("demote suspended admin row = %v", err)
	}
	if err := db.RemoveGroupMember(ctx, alice, "lab", "bob"); err != nil {
		t.Fatalf("remove suspended member = %v", err)
	}
	// A suspended tenant cannot join the group again.
	err := db.SetGroupMember(ctx, alice, "lab", "bob", "member")
	if denied, ok := err.(api.Error); !ok || denied.Code != "FORBIDDEN" {
		t.Fatalf("add suspended tenant = %v, want FORBIDDEN", err)
	}
}

func TestGroupArchive(t *testing.T) {
	ctx := t.Context()
	db := groupStore(t)
	platform := api.UserInfo{Username: "admin", Role: "admin"}
	if _, err := db.CreateGroup(ctx, api.CreateGroupRequest{DisplayName: "lab"}, "admin"); err != nil {
		t.Fatal(err)
	}
	if err := db.SetGroupMember(ctx, platform, "lab", "alice", "member"); err != nil {
		t.Fatal(err)
	}
	archived := "archived"
	if err := db.UpdateGroup(ctx, "lab", api.GroupPatch{Status: &archived}, "admin"); err != nil {
		t.Fatal(err)
	}
	group, err := db.GroupByID(ctx, "lab")
	if err != nil || group.Status != "archived" {
		t.Fatalf("archived group = %+v, %v", group, err)
	}
	// An archived group takes no new artifact.
	if _, _, err := db.CreateArtifact(ctx, "alice", "group/lab", "dataset", "weights", "", nil); err == nil {
		t.Fatal("artifact created under an archived group")
	}
	active := "active"
	if err := db.UpdateGroup(ctx, "lab", api.GroupPatch{Status: &active}, "admin"); err != nil {
		t.Fatal(err)
	}
	if a, _, err := db.CreateArtifact(ctx, "alice", "group/lab", "dataset", "weights", "", nil); err != nil {
		t.Fatalf("artifact after unarchive = %v", err)
	} else {
		// A new version under an archived group is refused.
		if err := db.UpdateGroup(ctx, "lab", api.GroupPatch{Status: &archived}, "admin"); err != nil {
			t.Fatal(err)
		}
		if _, err := db.AddArtifactVersion(ctx, "alice", a.ID); err == nil {
			t.Fatal("version added under an archived group")
		}
		// Publication and default selection are lifecycle writes an archived group refuses.
		if _, err := db.RequestPublication(ctx, "alice", a.ID, 1, false, false); errorCode(err) != "CONFLICT" {
			t.Fatalf("version published under an archived group = %v", err)
		}
		if err := db.SetDefaultGroup(ctx, "alice", "lab"); errorCode(err) != "CONFLICT" {
			t.Fatalf("default set to the archived group = %v", err)
		}
	}
}

func TestMemberLookup(t *testing.T) {
	ctx := t.Context()
	db := groupStore(t)
	platform := api.UserInfo{Username: "admin", Role: "admin"}
	admin := api.UserInfo{TenantID: "alice", Username: "alice"}
	member := api.UserInfo{TenantID: "bob", Username: "bob"}
	if _, err := db.CreateGroup(ctx, api.CreateGroupRequest{DisplayName: "lab"}, "admin"); err != nil {
		t.Fatal(err)
	}
	if err := db.SetGroupMember(ctx, platform, "lab", "alice", "admin"); err != nil {
		t.Fatal(err)
	}
	if err := db.SetGroupMember(ctx, platform, "lab", "bob", "member"); err != nil {
		t.Fatal(err)
	}
	candidates, err := db.MemberLookup(ctx, admin, "lab", "c", 10)
	// The search is a contains match: alice and carol both contain c.
	if err != nil || len(candidates) != 2 || candidates[0].ID != "alice" || candidates[1].ID != "carol" {
		t.Fatalf("lookup c = %+v, %v", candidates, err)
	}
	if candidates, err = db.MemberLookup(ctx, admin, "lab", "ca", 10); err != nil || len(candidates) != 1 || candidates[0].Username != "carol" {
		t.Fatalf("lookup ca = %+v, %v", candidates, err)
	}
	if candidates, err = db.MemberLookup(ctx, platform, "lab", "", 10); err != nil || len(candidates) != 3 {
		t.Fatalf("lookup all = %+v, %v", candidates, err)
	}
	suspendTenant(t, db, "carol", "suspended")
	if candidates, err = db.MemberLookup(ctx, admin, "lab", "ca", 10); err != nil || len(candidates) != 0 {
		t.Fatalf("lookup suspended = %+v, %v", candidates, err)
	}
	// A plain member and a caller outside the group are refused.
	if _, err = db.MemberLookup(ctx, member, "lab", "c", 10); err == nil {
		t.Fatal("member lookup allowed")
	}
	if _, err = db.MemberLookup(ctx, api.UserInfo{TenantID: "carol", Username: "carol"}, "lab", "c", 10); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("outsider lookup = %v", err)
	}
}

// A personal artifact is keyed by its creator's username, not by any group: even when the
// seventh-onward suffix of that username happens to spell an archived group's ID, the
// artifact still publishes and adds versions.
func TestPersonalArtifactsIgnoreArchivedGroups(t *testing.T) {
	ctx := t.Context()
	db := groupStore(t)
	// SUBSTR('terenceliu', 7) = 'eliu': the username ends in the archived group's ID.
	owner, err := db.UpsertIdentity(ctx, api.UserInfo{Issuer: "test", Subject: "terenceliu", Username: "terenceliu"}, true, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.CreateGroup(ctx, api.CreateGroupRequest{DisplayName: "eliu"}, "admin"); err != nil {
		t.Fatal(err)
	}
	archived := "archived"
	if err := db.UpdateGroup(ctx, "eliu", api.GroupPatch{Status: &archived}, "admin"); err != nil {
		t.Fatal(err)
	}
	a, _, err := db.CreateArtifact(ctx, owner.ID, "terenceliu", "dataset", "weights", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	publish(t, db, owner.ID, a.ID, 1)
	if _, err := db.AddArtifactVersion(ctx, owner.ID, a.ID); err != nil {
		t.Fatalf("version added to a personal artifact = %v", err)
	}
}
