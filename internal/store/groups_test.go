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
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	"k8s.io/utils/ptr"
)

// groupDatabase opens SQLite, or PostgreSQL when HEPH_TEST_POSTGRES_DSN names a database
// whose owner may create databases, with three active tenants. It returns the DSN so that a
// test can reopen the database.
func groupDatabase(t *testing.T) (db *Store, driver, dsn string) {
	t.Helper()
	ctx := t.Context()
	driver, dsn = "sqlite", filepath.Join(t.TempDir(), "groups.db")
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
	return db, driver, dsn
}

// groupStore opens a database of its own for one test, with three active tenants.
func groupStore(t *testing.T) *Store {
	db, _, _ := groupDatabase(t)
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
	for _, name := range []string{"lab", "research", "private"} {
		if _, err := db.CreateGroup(ctx, api.CreateGroupRequest{DisplayName: name}, "admin"); err != nil {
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
	want := []api.GroupMembership{{ID: "lab", DisplayName: "lab", Role: "admin", Status: "active"}, {ID: "research", DisplayName: "research", Role: "member", Status: "active"}}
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

func TestGroupSubmissionWithSingleConnection(t *testing.T) {
	db := groupStore(t)
	db.db.SetMaxOpenConns(1)
	if db.lockDB != nil {
		db.lockDB.SetMaxOpenConns(1)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	if _, err := db.CreateGroup(ctx, api.CreateGroupRequest{DisplayName: "lab"}, "admin"); err != nil {
		t.Fatal(err)
	}
	if err := db.WithGroupSubmissionLock(ctx, "lab", func(ctx context.Context) error {
		return db.WithTenantStorageLock(ctx, "u-alice", func() error {
			_, err := db.GroupByID(ctx, "lab")
			return err
		})
	}); err != nil {
		t.Fatal(err)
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
	if _, err := db.CreateGroup(ctx, api.CreateGroupRequest{DisplayName: "lab"}, "admin"); err != nil {
		t.Fatal(err)
	}
	for _, req := range []api.CreateGroupRequest{{DisplayName: ""}, {DisplayName: " \t "}, {DisplayName: strings.Repeat("名", 81)},
		{DisplayName: "lab", Description: strings.Repeat("a", 501)}} {
		var detail api.Error
		if _, err := db.CreateGroup(ctx, req, "admin"); !errors.As(err, &detail) || detail.Code != "INVALID_ARGUMENT" {
			t.Fatalf("create group %+v = %v, want INVALID_ARGUMENT", req, err)
		}
	}
	if _, err := db.CreateGroup(ctx, api.CreateGroupRequest{DisplayName: "empty"}, "admin"); err != nil {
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
		{ID: "empty", DisplayName: "empty", Status: "active", AllowedDatasets: []string{}, BillingState: "normal", Members: []api.GroupMember{}},
		{ID: "lab", DisplayName: "lab", Status: "active", AllowedDatasets: []string{}, BillingState: "normal", Members: []api.GroupMember{aliceMember, bobMember}},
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
		{"alice", "group.member.remove", "lab", `{"tenant_id":"bob"}`}:                  true,
		{"alice", "group.member.set", "lab", `{"tenant_id":"bob","role":"admin"}`}:      true,
		{"admin", "group.member.set", "lab", `{"tenant_id":"alice","role":"admin"}`}:    true,
		{"admin", "group.member.set", "lab", `{"tenant_id":"bob","role":"member"}`}:     true,
		{"admin", "group.create", "empty", `{"display_name":"empty","description":""}`}: true,
		{"admin", "group.create", "lab", `{"display_name":"lab","description":""}`}:     true,
	}
	if total != len(expected) || !reflect.DeepEqual(audit, expected) {
		t.Fatalf("audit = %v, total = %d", audit, total)
	}
}

func TestGroupGovernanceUpdate(t *testing.T) {
	ctx := t.Context()
	db := groupStore(t)
	platform := api.UserInfo{Username: "admin", Role: "admin", TenantID: "carol"}
	if _, err := db.CreateGroup(ctx, api.CreateGroupRequest{DisplayName: "lab"}, "admin"); err != nil {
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

func TestGroupSlug(t *testing.T) {
	for _, c := range []struct{ name, want string }{
		{"Vision Lab", "vision-lab"},
		{"  NLP_Group\t", "nlp-group"},
		{"AI & Robotics 3D Lab", "ai-robotics-3d-lab"},
		{"3D Vision", "3d-vision"},
		{"École Polytechnique", "ecole-polytechnique"},
		// A long name is cut back to a word boundary once half of the limit fits.
		{"Computer Vision and Robotics Lab", "computer-vision-and"},
		{"Natural Language Processing", "natural-language"},
		{"AI Research Laboratory for Robotics", "ai-research"},
		{"The Computational Neuroscience Laboratory", "the-computational"},
		{"InternationalResearchInstituteAndItsPartners", "internationalresearc"},
		// A name without letters or digits spells none.
		{"视觉实验室", ""},
		{"!!!", ""},
	} {
		if got := groupSlug(c.name); got != c.want {
			t.Errorf("groupSlug(%q) = %q, want %q", c.name, got, c.want)
		}
	}
}

var randomID = regexp.MustCompile(`^[a-z2-9]{8}$`)

func TestGroupIdentity(t *testing.T) {
	ctx := t.Context()
	db := groupStore(t)
	platform := api.UserInfo{Username: "admin", Role: "admin"}
	create := func(req api.CreateGroupRequest) api.Group {
		t.Helper()
		group, err := db.CreateGroup(ctx, req, "admin")
		if err != nil {
			t.Fatal(err)
		}
		return group
	}
	vision := create(api.CreateGroupRequest{DisplayName: " Vision Lab "})
	want := api.Group{ID: "vision-lab", DisplayName: "Vision Lab", Status: "active", AllowedDatasets: []string{}, BillingState: "normal", Members: []api.GroupMember{}}
	if !reflect.DeepEqual(vision, want) {
		t.Fatalf("created = %+v, want %+v", vision, want)
	}
	// A group of the same name is told apart by the next number.
	if group := create(api.CreateGroupRequest{DisplayName: "Vision Lab", Description: "Second one"}); group.ID != "vision-lab-2" || group.Description != "Second one" {
		t.Fatalf("second Vision Lab = %+v", group)
	}
	// A name that spells no letters or digits gets a random ID and keeps its name.
	unknown := create(api.CreateGroupRequest{DisplayName: "视觉实验室"})
	if !randomID.MatchString(unknown.ID) || unknown.DisplayName != "视觉实验室" {
		t.Fatalf("unnamed ID = %+v", unknown)
	}
	for _, p := range []api.GroupPatch{{DisplayName: ptr.To(" ")}, {DisplayName: ptr.To(strings.Repeat("名", 81))}, {Description: ptr.To(strings.Repeat("a", 501))}} {
		var detail api.Error
		if err := db.UpdateGroup(ctx, "vision-lab", p, "admin"); !errors.As(err, &detail) || detail.Code != "INVALID_ARGUMENT" {
			t.Fatalf("update %+v = %v, want INVALID_ARGUMENT", p, err)
		}
	}
	// Renaming changes what a group is shown by, never how it is addressed.
	if err := db.UpdateGroup(ctx, "vision-lab", api.GroupPatch{DisplayName: ptr.To("Robotics Lab"), Description: ptr.To(" Legged robots ")}, "admin"); err != nil {
		t.Fatal(err)
	}
	if err := db.UpdateGroup(ctx, "vision-lab", api.GroupPatch{Description: ptr.To("")}, "admin"); err != nil {
		t.Fatal(err)
	}
	if group, err := db.GroupByID(ctx, "vision-lab"); err != nil || group.ID != "vision-lab" || group.DisplayName != "Robotics Lab" || group.Description != "" {
		t.Fatalf("renamed = %+v, %v", group, err)
	}
	if err := db.UpdateGroup(ctx, "ghost", api.GroupPatch{DisplayName: ptr.To("Ghost")}, "admin"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("unknown group: %v", err)
	}
	// A renamed group is still addressed by the same ID.
	if err := db.SetGroupMember(ctx, platform, "vision-lab", "alice", "member"); err != nil {
		t.Fatal(err)
	}
	if err := db.SetDefaultGroup(ctx, "alice", "vision-lab"); err != nil {
		t.Fatal(err)
	}
	if group, err := db.SelectGroup(ctx, "alice", ""); err != nil || group.DisplayName != "Robotics Lab" {
		t.Fatalf("selection by ID = %+v, %v", group, err)
	}
	membership := []api.GroupMembership{{ID: "vision-lab", DisplayName: "Robotics Lab", Role: "member", Default: true, Status: "active"}}
	if memberships, err := db.GroupsForTenant(ctx, "alice"); err != nil || !reflect.DeepEqual(memberships, membership) {
		t.Fatalf("memberships = %+v, %v", memberships, err)
	}
	// Lists follow the names, not the IDs they keep: Alpha, Robotics Lab, then Vision Lab.
	create(api.CreateGroupRequest{DisplayName: "Alpha"})
	groups, err := db.Groups(ctx)
	if err != nil || len(groups) != 4 {
		t.Fatalf("groups = %+v, %v", groups, err)
	}
	var ids []string
	for _, group := range groups {
		ids = append(ids, group.ID)
	}
	if !slices.Equal(ids[:3], []string{"alpha", "vision-lab", "vision-lab-2"}) {
		t.Fatalf("groups are ordered %v", ids)
	}
}

// TestGroupRejectsNUL covers the one character PostgreSQL cannot store in a text column. It is
// refused like any other invalid input, before a group is written or changed.
func TestGroupRejectsNUL(t *testing.T) {
	ctx := t.Context()
	db := groupStore(t)
	invalid := func(err error) bool {
		var detail api.Error
		return errors.As(err, &detail) && detail.Code == "INVALID_ARGUMENT"
	}
	for _, req := range []api.CreateGroupRequest{{DisplayName: "La\x00b"}, {DisplayName: "Lab", Description: "Le\x00ged"}} {
		if _, err := db.CreateGroup(ctx, req, "admin"); !invalid(err) {
			t.Errorf("create %+v = %v, want INVALID_ARGUMENT", req, err)
		}
	}
	if groups, err := db.Groups(ctx); err != nil || len(groups) != 0 {
		t.Fatalf("a refused request wrote a group: %+v, %v", groups, err)
	}
	if _, err := db.CreateGroup(ctx, api.CreateGroupRequest{DisplayName: "Lab", Description: "Legged"}, "admin"); err != nil {
		t.Fatal(err)
	}
	for _, p := range []api.GroupPatch{{DisplayName: ptr.To("La\x00b")}, {Description: ptr.To("Le\x00ged")}} {
		if err := db.UpdateGroup(ctx, "lab", p, "admin"); !invalid(err) {
			t.Errorf("update %+v = %v, want INVALID_ARGUMENT", p, err)
		}
	}
	if group, err := db.GroupByID(ctx, "lab"); err != nil || group.DisplayName != "Lab" || group.Description != "Legged" {
		t.Fatalf("group after a refused change = %+v, %v", group, err)
	}
}

// TestConcurrentGroupsOfOneName creates one display name from several requests at once.
func TestConcurrentGroupsOfOneName(t *testing.T) {
	db := groupStore(t)
	ctx := t.Context()
	// Open the connections before the creations, so that they really overlap.
	var ready sync.WaitGroup
	for range 2 {
		ready.Add(1)
		go func() { defer ready.Done(); _ = db.db.PingContext(ctx) }()
	}
	ready.Wait()
	const count = 8
	ids := make([]string, count)
	start := make(chan struct{})
	var done sync.WaitGroup
	for i := range count {
		done.Add(1)
		go func() {
			defer done.Done()
			<-start
			group, err := db.CreateGroup(ctx, api.CreateGroupRequest{DisplayName: "Vision Lab"}, "admin")
			if err != nil {
				t.Error(err)
				return
			}
			ids[i] = group.ID
		}()
	}
	close(start)
	done.Wait()
	want := []string{"vision-lab"}
	for n := 2; n <= count; n++ {
		want = append(want, fmt.Sprintf("vision-lab-%d", n))
	}
	slices.Sort(ids)
	if !slices.Equal(ids, want) {
		t.Fatalf("IDs of %d groups of one name = %v, want %v", count, ids, want)
	}
}

// TestUpgradeGroupNames opens a database written before groups had display names.
func TestUpgradeGroupNames(t *testing.T) {
	ctx := t.Context()
	db, driver, dsn := groupDatabase(t)
	var err error
	platform := api.UserInfo{Role: "admin"}
	for _, stmt := range []string{
		`INSERT INTO groups (id) VALUES ('lab'),('legacy-7f0b1c2d')`,
		`ALTER TABLE groups DROP COLUMN display_name`,
		`ALTER TABLE groups DROP COLUMN description`,
		`DELETE FROM schema_migrations WHERE name='group-names'`,
	} {
		if _, err := db.db.ExecContext(ctx, stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	if err := db.SetGroupMember(ctx, platform, "lab", "alice", "member"); err != nil {
		t.Fatal(err)
	}
	if err := db.SetDefaultGroup(ctx, "alice", "lab"); err != nil {
		t.Fatal(err)
	}
	names := [2]string{"lab", "Vision Lab"}
	for iteration := range names {
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
		if db, err = Open(ctx, driver, dsn); err != nil {
			t.Fatal(err)
		}
		// An existing group keeps its ID and is shown by it until it is renamed.
		want := api.GroupMembership{ID: "lab", DisplayName: names[iteration], Role: "member", Default: true, Status: "active"}
		if memberships, err := db.GroupsForTenant(ctx, "alice"); err != nil || !reflect.DeepEqual(memberships, []api.GroupMembership{want}) {
			t.Fatalf("memberships = %+v, %v", memberships, err)
		}
		if group, err := db.SelectGroup(ctx, "alice", ""); err != nil || group.ID != "lab" || group.DisplayName != names[iteration] || group.Description != "" {
			t.Fatalf("lab after upgrade = %+v, %v", group, err)
		}
		if group, err := db.GroupByID(ctx, "legacy-7f0b1c2d"); err != nil || group.DisplayName != "legacy-7f0b1c2d" {
			t.Fatalf("legacy group after upgrade = %+v, %v", group, err)
		}
		// A group created after the upgrade does not take an existing ID.
		if group, err := db.CreateGroup(ctx, api.CreateGroupRequest{DisplayName: "Lab"}, "admin"); err != nil || group.ID != "lab-2" {
			t.Fatalf("Lab after upgrade = %+v, %v", group, err)
		}
		if _, err := db.db.ExecContext(ctx, "DELETE FROM groups WHERE id='lab-2'"); err != nil {
			t.Fatal(err)
		}
		// A rename outlives the next start, and so does the ID.
		if err := db.UpdateGroup(ctx, "lab", api.GroupPatch{DisplayName: ptr.To("Vision Lab")}, "admin"); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { _ = db.Close() })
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
	if _, err := db.CreateGroup(t.Context(), api.CreateGroupRequest{DisplayName: "lab"}, "admin"); err != nil {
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
			[]api.GroupMembership{{ID: "lab", DisplayName: "lab", Role: "member", Status: "active"}}},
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
