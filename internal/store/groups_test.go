package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	"k8s.io/utils/ptr"
)

// groupStore opens SQLite, or PostgreSQL when HEPH_TEST_POSTGRES_DSN names a database whose
// owner may create databases. Each test gets its own database with three active tenants.
func groupStore(t *testing.T) *Store {
	t.Helper()
	ctx := t.Context()
	driver, dsn := "sqlite", filepath.Join(t.TempDir(), "groups.db")
	if admin := os.Getenv("HEPH_TEST_POSTGRES_DSN"); admin != "" {
		driver, dsn = "postgres", postgresDatabase(t, admin)
	}
	db, err := Open(ctx, driver, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	for _, id := range []string{"alice", "bob", "carol"} {
		if _, err := db.db.ExecContext(ctx, db.bind(`INSERT INTO tenants (id,issuer,username,email,namespace,auth_source,status,role,created_at)
			VALUES (?,'issuer',?,'','u-'||?,'local','active','member',1)`), id, id, id); err != nil {
			t.Fatal(err)
		}
	}
	return db
}

// postgresDatabase creates an empty database for one test and returns its DSN.
func postgresDatabase(t *testing.T, dsn string) string {
	t.Helper()
	ctx := t.Context()
	admin, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = admin.Close() })
	name := fmt.Sprintf("heph_test_%x", rand.Int64())
	if _, err := admin.ExecContext(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := admin.ExecContext(context.Background(), "DROP DATABASE "+name); err != nil {
			t.Error(err)
		}
	})
	u, err := url.Parse(dsn)
	if err != nil || u.Scheme == "" {
		return dsn + " dbname=" + name
	}
	u.Path = "/" + name
	return u.String()
}

func TestGroupMembershipSelection(t *testing.T) {
	ctx := t.Context()
	db := groupStore(t)
	platform := api.UserInfo{Username: "admin", Role: "admin"}
	alice := api.UserInfo{TenantID: "alice", Username: "alice"}
	for _, id := range []string{"lab", "research", "private", strings.Repeat("a", 60)} {
		if err := db.CreateGroup(ctx, id, "admin"); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.SetGroupMember(ctx, platform, "lab", "alice", "admin"); err != nil {
		t.Fatal(err)
	}
	if err := db.SetGroupMember(ctx, platform, "research", "alice", "member"); err != nil {
		t.Fatal(err)
	}
	if err := db.SetGroupMember(ctx, platform, "private", "alice", "owner"); err == nil {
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
	for selected, expected := range map[string]string{"": "lab", "research": "research"} {
		group, err := db.SelectGroup(ctx, "alice", selected)
		if err != nil || group.ID != expected {
			t.Fatalf("selection %q = %+v, %v", selected, group, err)
		}
	}
	for _, selected := range []string{"private", ""} {
		if _, err := db.SelectGroup(ctx, "bob", selected); !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("selection %q by a tenant outside the group: %v", selected, err)
		}
	}
	if _, err := db.SelectGroup(ctx, "alice", "private"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("nonmember selection: %v", err)
	}
	if err := db.RemoveGroupMember(ctx, alice, "lab", "alice"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SelectGroup(ctx, "alice", ""); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("revoked default: %v", err)
	}
}

func TestGroupMembershipAdministration(t *testing.T) {
	ctx := t.Context()
	db := groupStore(t)
	platform := api.UserInfo{Username: "admin", Role: "admin"}
	alice := api.UserInfo{TenantID: "alice", Username: "alice"}
	bob := api.UserInfo{TenantID: "bob", Username: "bob"}
	carol := api.UserInfo{TenantID: "carol", Username: "carol"}
	if groups, err := db.Groups(ctx); err != nil || !reflect.DeepEqual(groups, []api.Group{}) {
		t.Fatalf("groups before creation = %+v, %v", groups, err)
	}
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
		if err := db.SetGroupMember(ctx, platform, member[0], member[1], member[2]); err != nil {
			t.Fatal(err)
		}
	}
	for _, ref := range [][2]string{{"lab", "ghost"}, {"ghost", "alice"}} {
		if err := db.SetGroupMember(ctx, platform, ref[0], ref[1], "member"); !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("unknown group or tenant %v accepted: %v", ref, err)
		}
	}
	aliceMember := api.GroupMember{TenantID: "alice", Username: "alice", Role: "admin"}
	bobMember := api.GroupMember{TenantID: "bob", Username: "bob", Role: "member"}
	// A new group starts unbound, without a dataset override and with an empty balance.
	want := []api.Group{
		{ID: "empty", AllowedDatasets: []string{}, BillingState: "normal", Members: []api.GroupMember{}},
		{ID: "lab", AllowedDatasets: []string{}, BillingState: "normal", Members: []api.GroupMember{aliceMember, bobMember}},
	}
	if groups, err := db.Groups(ctx); err != nil || !reflect.DeepEqual(groups, want) {
		t.Fatalf("groups = %+v, %v", groups, err)
	}
	if group, err := db.Group(ctx, platform, "lab"); err != nil || !reflect.DeepEqual(group, want[1]) {
		t.Fatalf("lab = %+v, %v", group, err)
	}
	if _, err := db.Group(ctx, platform, "ghost"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("unknown group: %v", err)
	}
	// A member without the admin role is forbidden. A caller outside the group looks the
	// same as a missing group.
	administer := []func(u api.UserInfo) error{
		func(u api.UserInfo) error { _, err := db.Group(ctx, u, "lab"); return err },
		func(u api.UserInfo) error { return db.SetGroupMember(ctx, u, "lab", "carol", "admin") },
		func(u api.UserInfo) error { return db.RemoveGroupMember(ctx, u, "lab", "bob") },
	}
	for _, call := range administer {
		var detail api.Error
		if err := call(bob); !errors.As(err, &detail) || detail.Code != "FORBIDDEN" {
			t.Fatalf("member without the admin role: %v", err)
		}
		if err := call(carol); !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("caller outside the group: %v", err)
		}
	}
	if group, err := db.Group(ctx, alice, "lab"); err != nil || !reflect.DeepEqual(group, want[1]) {
		t.Fatalf("lab for its administrator = %+v, %v", group, err)
	}
	if err := db.SetGroupMember(ctx, alice, "lab", "bob", "admin"); err != nil {
		t.Fatal(err)
	}
	if err := db.RemoveGroupMember(ctx, alice, "lab", "bob"); err != nil {
		t.Fatal(err)
	}
	if err := db.RemoveGroupMember(ctx, alice, "lab", "bob"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("missing membership removal: %v", err)
	}
	want[1].Members = []api.GroupMember{aliceMember}
	if group, err := db.Group(ctx, alice, "lab"); err != nil || !reflect.DeepEqual(group, want[1]) {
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
		{"alice", "group.member.remove", "lab", `{"tenant_id":"bob"}`}:               true,
		{"alice", "group.member.set", "lab", `{"tenant_id":"bob","role":"admin"}`}:   true,
		{"admin", "group.member.set", "lab", `{"tenant_id":"alice","role":"admin"}`}: true,
		{"admin", "group.member.set", "lab", `{"tenant_id":"bob","role":"member"}`}:  true,
		{"admin", "group.create", "empty", "{}"}:                                     true,
		{"admin", "group.create", "lab", "{}"}:                                       true,
	}
	if total != len(expected) || !reflect.DeepEqual(audit, expected) {
		t.Fatalf("audit = %v, total = %d", audit, total)
	}
}

func TestGroupGovernanceUpdate(t *testing.T) {
	ctx := t.Context()
	db := groupStore(t)
	platform := api.UserInfo{Username: "admin", Role: "admin", TenantID: "carol"}
	if err := db.CreateGroup(ctx, "lab", "admin"); err != nil {
		t.Fatal(err)
	}
	update := func(p api.GroupPatch) api.Group {
		t.Helper()
		if err := db.UpdateGroup(ctx, "lab", p, "admin"); err != nil {
			t.Fatal(err)
		}
		groups, err := db.Groups(ctx)
		if err != nil || len(groups) != 1 {
			t.Fatalf("groups = %+v, %v", groups, err)
		}
		return groups[0]
	}
	// An empty patch leaves the group unbound to any queue.
	if group := update(api.GroupPatch{}); group.ClusterQueue != "" || group.Cohort != "" || group.DatasetsOverridden {
		t.Fatalf("new group = %+v", group)
	}
	if group := update(api.GroupPatch{ClusterQueue: ptr.To("research-cq"), Cohort: ptr.To("research-pool")}); group.ClusterQueue != "research-cq" || group.Cohort != "research-pool" {
		t.Fatalf("binding = %+v", group)
	}
	if group := update(api.GroupPatch{AllowedDatasets: ptr.To([]string{})}); !group.DatasetsOverridden || len(group.AllowedDatasets) != 0 || group.ClusterQueue != "research-cq" {
		t.Fatalf("dataset override = %+v", group)
	}
	if err := db.SetGroupMember(ctx, platform, "lab", "alice", "member"); err != nil {
		t.Fatal(err)
	}
	groups, err := db.TenantGroups(ctx, "alice")
	if err != nil || len(groups) != 1 || groups[0].ID != "lab" || groups[0].ClusterQueue != "research-cq" || !groups[0].DatasetsOverridden {
		t.Fatalf("tenant groups = %+v, %v", groups, err)
	}
	if group := update(api.GroupPatch{ResetAllowedDatasets: true}); group.DatasetsOverridden || group.Cohort != "research-pool" {
		t.Fatalf("reset = %+v", group)
	}
	if err := db.UpdateGroup(ctx, "ghost", api.GroupPatch{Cohort: ptr.To("pool")}, "admin"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("unknown group: %v", err)
	}
	type key struct{ Actor, Action, Target string }
	audit := map[key]bool{}
	entries, _, err := db.AuditPage(ctx, 100, 0, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		audit[key{entry.Actor, entry.Action, entry.Target}] = true
	}
	expected := map[key]bool{{"admin", "group.create", "lab"}: true, {"admin", "group.update", "lab"}: true, {"admin", "group.member.set", "lab"}: true}
	if len(entries) != 6 || !reflect.DeepEqual(audit, expected) {
		t.Fatalf("audit = %v, total = %d", audit, len(entries))
	}
}

// concurrently runs two operations at the same time and returns their errors.
func concurrently(f, g func() error) (errF, errG error) {
	start := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); <-start; errF = f() }()
	go func() { defer wg.Done(); <-start; errG = g() }()
	close(start)
	wg.Wait()
	return errF, errG
}

// revoked reports whether err denies a group administrator whose role was removed, or
// downgraded to member.
func revoked(err error, removed bool) bool {
	if removed {
		return errors.Is(err, sql.ErrNoRows)
	}
	var detail api.Error
	return errors.As(err, &detail) && detail.Code == "FORBIDDEN"
}

func TestConcurrentGroupAdminRevocation(t *testing.T) {
	db := groupStore(t)
	platform := api.UserInfo{Username: "admin", Role: "admin"}
	alice := api.UserInfo{TenantID: "alice", Username: "alice"}
	bob := api.UserInfo{TenantID: "bob", Username: "bob"}
	aliceAdmin := api.GroupMember{TenantID: "alice", Username: "alice", Role: "admin"}
	bobAdmin := api.GroupMember{TenantID: "bob", Username: "bob", Role: "admin"}
	grant := func(ctx context.Context) error {
		for _, id := range []string{"alice", "bob"} {
			if err := db.SetGroupMember(ctx, platform, "lab", id, "admin"); err != nil {
				return err
			}
		}
		return nil
	}
	if err := db.CreateGroup(t.Context(), "lab", "admin"); err != nil {
		t.Fatal(err)
	}

	t.Run("mutual removal", func(t *testing.T) {
		ctx := t.Context()
		for range 100 {
			if err := grant(ctx); err != nil {
				t.Fatal(err)
			}
			errAlice, errBob := concurrently(
				func() error { return db.RemoveGroupMember(ctx, alice, "lab", "bob") },
				func() error { return db.RemoveGroupMember(ctx, bob, "lab", "alice") })
			// The administrator removed first can no longer remove the other.
			var winner api.GroupMember
			switch {
			case errAlice == nil && errors.Is(errBob, sql.ErrNoRows):
				winner = aliceAdmin
			case errBob == nil && errors.Is(errAlice, sql.ErrNoRows):
				winner = bobAdmin
			default:
				t.Fatalf("alice: %v, bob: %v", errAlice, errBob)
			}
			if group, err := db.Group(ctx, platform, "lab"); err != nil || !reflect.DeepEqual(group.Members, []api.GroupMember{winner}) {
				t.Fatalf("members = %+v, %v", group.Members, err)
			}
		}
	})

	// Alice keeps administering the group while Bob revokes her role. Each of her operations
	// either completes before the revocation or is denied by it.
	type revocation struct {
		name    string
		removed bool
		revoke  func(ctx context.Context) error
		members []api.GroupMembership // what Alice keeps afterwards
	}
	revocations := []revocation{
		{"demotion", false, func(ctx context.Context) error { return db.SetGroupMember(ctx, bob, "lab", "alice", "member") },
			[]api.GroupMembership{{ID: "lab", Role: "member"}}},
		{"removal", true, func(ctx context.Context) error { return db.RemoveGroupMember(ctx, bob, "lab", "alice") }, []api.GroupMembership{}},
	}
	untilRevoked := func(t *testing.T, r revocation, operation func(ctx context.Context) error) {
		t.Helper()
		iteration := func(ctx context.Context) error {
			if err := grant(ctx); err != nil {
				return err
			}
			repeated := func() error {
				for {
					if err := operation(ctx); err != nil {
						return err
					}
				}
			}
			landing := func() error {
				time.Sleep(rand.N(time.Millisecond))
				return r.revoke(ctx)
			}
			err, errRevoke := concurrently(repeated, landing)
			if errRevoke != nil {
				return errRevoke
			}
			if !revoked(err, r.removed) {
				return fmt.Errorf("operation was not denied: %w", err)
			}
			// The revocation outlives every operation Alice had in flight.
			members, err := db.GroupsForTenant(ctx, "alice")
			if err != nil || !reflect.DeepEqual(members, r.members) {
				return fmt.Errorf("memberships after revocation = %+v, %v", members, err)
			}
			return nil
		}
		for range 50 {
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			err := iteration(ctx)
			cancel()
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, r := range revocations {
		t.Run("roster read during "+r.name, func(t *testing.T) {
			untilRevoked(t, r, func(ctx context.Context) error {
				group, err := db.Group(ctx, alice, "lab")
				if err != nil {
					return err
				}
				// A read that succeeds must still list its reader as an administrator.
				if !slices.Contains(group.Members, aliceAdmin) {
					return errors.New("roster no longer lists its reader as an administrator")
				}
				return nil
			})
		})
		t.Run("membership change during "+r.name, func(t *testing.T) {
			// Restoring her own role is the change a stale authorization would leave behind.
			untilRevoked(t, r, func(ctx context.Context) error { return db.SetGroupMember(ctx, alice, "lab", "alice", "admin") })
		})
	}
}
