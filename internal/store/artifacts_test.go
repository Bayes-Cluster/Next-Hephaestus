package store

import (
	"context"
	"database/sql"
	"errors"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	"github.com/google/uuid"
	"k8s.io/utils/ptr"
)

func errorCode(err error) string {
	var detail api.Error
	errors.As(err, &detail)
	return detail.Code
}

func createArtifact(t *testing.T, db *Store, tenantID, owner, kind, name, description string, tags ...string) api.Artifact {
	t.Helper()
	a, _, err := db.CreateArtifact(t.Context(), tenantID, owner, kind, name, description, tags)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// publish approves a version by finishing the copy its publication queued.
func publish(t *testing.T, db *Store, tenantID, id string, version int) {
	t.Helper()
	v, err := db.RequestPublication(t.Context(), tenantID, id, version, false, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.FinishArtifactCopy(t.Context(), v.ID, 1, true, 0); err != nil {
		t.Fatal(err)
	}
}

// artifactPage lists under a group a whole page of up to 50 artifacts unless the options name
// a smaller one.
func artifactPage(t *testing.T, db *Store, tenantID, groupID string, opt api.ArtifactListOptions) ([]api.Artifact, int) {
	t.Helper()
	if opt.Limit == 0 {
		opt.Limit = 50
	}
	items, total, err := db.Artifacts(t.Context(), tenantID, groupID, opt)
	if err != nil {
		t.Fatal(err)
	}
	return items, total
}

// artifactNames lists owner/name, and after a bracket the versions a page carries and whether
// the caller created the artifact.
func artifactNames(items []api.Artifact) []string {
	out := make([]string, 0, len(items))
	for _, a := range items {
		versions := make([]string, 0, len(a.Versions))
		for _, v := range a.Versions {
			versions = append(versions, "v"+strconv.Itoa(v.Version)+":"+v.Status)
		}
		row := a.Owner + "/" + a.Name
		if len(versions) > 0 || a.Owned {
			row += " [" + strings.Join(versions, " ")
			if a.Owned {
				row += " owned"
			}
			row += "]"
		}
		out = append(out, row)
	}
	return out
}

func TestArtifactListingActsUnderOneGroup(t *testing.T) {
	ctx := t.Context()
	db := groupStore(t)
	platform := api.UserInfo{Role: "admin"}
	// A group is created by display name and addressed by the ID the store derives from it.
	for group, members := range map[string][]string{"lab": {"alice", "carol"}, "other": {"bob", "carol"}} {
		if _, err := db.CreateGroup(ctx, api.CreateGroupRequest{DisplayName: group}, "admin"); err != nil {
			t.Fatal(err)
		}
		for _, member := range members {
			if err := db.SetGroupMember(ctx, platform, group, member, "member"); err != nil {
				t.Fatal(err)
			}
		}
	}
	createArtifact(t, db, "alice", "alice", "dataset", "alpha", "", "nlp")
	released := createArtifact(t, db, "alice", "alice", "model", "released", "", "nlp")
	if _, err := db.AddArtifactVersion(ctx, "alice", released.ID); err != nil {
		t.Fatal(err)
	}
	publish(t, db, "alice", released.ID, 1)
	shared := createArtifact(t, db, "alice", "group/lab", "dataset", "shared", "", "lab")
	createArtifact(t, db, "carol", "group/other", "dataset", "notes", "", "other")
	createArtifact(t, db, "bob", "bob", "dataset", "alpha", "secret", "nlp")
	open := createArtifact(t, db, "bob", "bob", "model", "open", "", "public")
	publish(t, db, "bob", open.ID, 1)
	team := createArtifact(t, db, "bob", "group/other", "model", "team", "", "other")
	publish(t, db, "bob", team.ID, 1)
	all := api.ArtifactListOptions{Limit: 50}
	personal := []string{"alice/released [v1:approved]", "bob/open [v1:approved]"}

	// The creator sees every version, everyone else only the approved ones.
	if rows, _ := artifactPage(t, db, "alice", "lab", all); !slices.Equal(artifactNames(rows), []string{
		"alice/alpha [v1:private owned]", "alice/released [v1:approved v2:private owned]",
		"bob/open [v1:approved]", "group/lab/shared [v1:private owned]",
	}) {
		t.Fatalf("alice's page = %q", artifactNames(rows))
	}
	// Carol belongs to both groups. Each listing holds its own group's artifacts — including
	// versions that are not approved yet — beside the personal and public artifacts. A member
	// who neither created nor administers the artifact owns none of it.
	if rows, _ := artifactPage(t, db, "carol", "lab", all); !slices.Equal(artifactNames(rows), append(slices.Clone(personal),
		"group/lab/shared [v1:private]")) {
		t.Fatalf("carol's lab page = %q", artifactNames(rows))
	}
	if rows, _ := artifactPage(t, db, "carol", "other", all); !slices.Equal(artifactNames(rows), append(slices.Clone(personal),
		"group/other/notes [v1:private owned]", "group/other/team [v1:approved]")) {
		t.Fatalf("carol's other page = %q", artifactNames(rows))
	}
	publish(t, db, "alice", shared.ID, 1)
	if rows, _ := artifactPage(t, db, "carol", "lab", all); !slices.Equal(artifactNames(rows), append(slices.Clone(personal),
		"group/lab/shared [v1:approved]")) {
		t.Fatalf("carol's lab page after the group publication = %q", artifactNames(rows))
	}
	if rows, _ := artifactPage(t, db, "bob", "other", all); !slices.Equal(artifactNames(rows), []string{
		"alice/released [v1:approved]", "bob/alpha [v1:private owned]", "bob/open [v1:approved owned]",
		"group/other/notes [v1:private]", "group/other/team [v1:approved owned]",
	}) {
		t.Fatalf("bob's page = %q", artifactNames(rows))
	}
	// Membership is read again on every listing.
	if err := db.RemoveGroupMember(ctx, platform, "lab", "carol"); err != nil {
		t.Fatal(err)
	}
	if rows, _ := artifactPage(t, db, "carol", "lab", all); !slices.Equal(artifactNames(rows), personal) {
		t.Fatalf("carol's lab page after leaving the group = %q", artifactNames(rows))
	}
	// By ID a caller reads any artifact they may read, whichever group they act under.
	if _, err := db.Artifact(ctx, "carol", shared.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("a former member read a group artifact: %v", err)
	}
	if a, err := db.Artifact(ctx, "carol", team.ID); err != nil || a.Owned || len(a.Versions) != 1 || a.Versions[0].Status != "approved" {
		t.Fatalf("carol read the other group's artifact: %+v, %v", a, err)
	}
	if a, err := db.Artifact(ctx, "carol", released.ID); err != nil || a.Name != "released" || a.Owned ||
		len(a.Versions) != 1 || a.Versions[0].Status != "approved" || a.Tags == nil {
		t.Fatalf("carol read %+v, %v", a, err)
	}
}

func TestArtifactPageFiltersSearchesAndPagesVisibleArtifactsOnly(t *testing.T) {
	ctx := t.Context()
	db := groupStore(t)
	for _, a := range []struct {
		kind, name, description string
		tags                    []string
	}{
		{"dataset", "credit", "Credit card payments", []string{"finance"}},
		{"model", "credit-score", "", []string{"ml", "finance"}},
		{"dataset", "fraud", "", []string{"ml"}},
		{"dataset", "ledger", "", nil},
	} {
		createArtifact(t, db, "alice", "alice", a.kind, a.name, a.description, a.tags...)
	}
	// Hidden artifacts carry the same names and tags and would answer the same searches.
	for _, name := range []string{"credit", "credit-risk", "fraud", "ledger"} {
		hidden := createArtifact(t, db, "bob", "bob", "dataset", name, "", "finance", "ml")
		if name == "fraud" {
			publish(t, db, "bob", hidden.ID, 1)
		}
	}
	if _, err := db.CreateGroup(ctx, api.CreateGroupRequest{DisplayName: "lab"}, "admin"); err != nil {
		t.Fatal(err)
	}
	if err := db.SetGroupMember(ctx, api.UserInfo{Role: "admin"}, "lab", "alice", "member"); err != nil {
		t.Fatal(err)
	}
	ledger := createArtifact(t, db, "alice", "group/lab", "dataset", "ledger", "", "ml")
	// A second group of the caller stays outside the listing of the first.
	if _, err := db.CreateGroup(ctx, api.CreateGroupRequest{DisplayName: "side"}, "admin"); err != nil {
		t.Fatal(err)
	}
	if err := db.SetGroupMember(ctx, api.UserInfo{Role: "admin"}, "side", "alice", "member"); err != nil {
		t.Fatal(err)
	}
	notes := createArtifact(t, db, "alice", "group/side", "dataset", "notes", "", "ml")

	for _, tc := range []struct {
		name string
		opt  api.ArtifactListOptions
		want []string
	}{
		{"name text", api.ArtifactListOptions{Query: "REDIT"}, []string{"alice/credit", "alice/credit-score"}},
		{"description is not searched", api.ArtifactListOptions{Query: "payments"}, nil},
		{"wildcards are literal", api.ArtifactListOptions{Query: "%"}, nil},
		{"another group of the caller is not searched", api.ArtifactListOptions{Query: "notes"}, nil},
		{"tag", api.ArtifactListOptions{Tag: " Finance "}, []string{"alice/credit", "alice/credit-score", "bob/fraud"}},
		{"tag matches a whole tag", api.ArtifactListOptions{Tag: "fin"}, nil},
		{"tag of another group of the caller", api.ArtifactListOptions{Tag: "ml"},
			[]string{"alice/credit-score", "alice/fraud", "bob/fraud", "group/lab/ledger"}},
		{"type and tag", api.ArtifactListOptions{Type: "model", Tag: "ml"}, []string{"alice/credit-score"}},
		{"private", api.ArtifactListOptions{Visibility: api.ArtifactPrivate},
			[]string{"alice/credit", "alice/credit-score", "alice/fraud", "alice/ledger"}},
		{"group", api.ArtifactListOptions{Visibility: api.ArtifactGroup}, []string{"group/lab/ledger"}},
		{"public", api.ArtifactListOptions{Visibility: api.ArtifactPublic}, []string{"bob/fraud"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rows, total := artifactPage(t, db, "alice", "lab", tc.opt)
			if total != len(tc.want) || !slices.Equal(artifactLabels(rows), tc.want) {
				t.Fatalf("page = %q, total %d, want %q", artifactLabels(rows), total, tc.want)
			}
		})
	}

	// Pages cover exactly the artifacts the caller may see, whatever is hidden beside them.
	for _, tc := range []struct {
		opt   api.ArtifactListOptions
		limit int
		pages [][]string
	}{
		{api.ArtifactListOptions{}, 2, [][]string{
			{"alice/credit", "alice/credit-score"}, {"alice/fraud", "alice/ledger"}, {"bob/fraud", "group/lab/ledger"}, {}}},
		{api.ArtifactListOptions{Query: "credit", Tag: "finance"}, 1, [][]string{
			{"alice/credit"}, {"alice/credit-score"}, {}}},
	} {
		total := len(slices.Concat(tc.pages...))
		for i, want := range tc.pages {
			opt := tc.opt
			opt.Limit, opt.Offset = tc.limit, i*tc.limit
			rows, n := artifactPage(t, db, "alice", "lab", opt)
			if n != total || !slices.Equal(artifactLabels(rows), want) {
				t.Fatalf("%+v offset %d: page = %q, total %d, want %q of %d", opt, opt.Offset, artifactLabels(rows), n, want, total)
			}
		}
	}
	// By ID the caller reads the artifact of their other group, and nobody outside a group
	// reads its unpublished artifact.
	if a, err := db.Artifact(ctx, "alice", notes.ID); err != nil || !a.Owned || a.Name != "notes" {
		t.Fatalf("alice read her other group's artifact: %+v, %v", a, err)
	}
	for _, unreadable := range []api.Artifact{ledger, notes} {
		if _, err := db.Artifact(ctx, "bob", unreadable.ID); !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("bob read a group artifact: %v", err)
		}
	}
}

func artifactLabels(items []api.Artifact) []string {
	out := make([]string, 0, len(items))
	for _, a := range items {
		out = append(out, a.Owner+"/"+a.Name)
	}
	return out
}

func TestArtifactMetadataUpdate(t *testing.T) {
	ctx := t.Context()
	db := groupStore(t)
	platform := api.UserInfo{Role: "admin"}
	if _, err := db.CreateGroup(ctx, api.CreateGroupRequest{DisplayName: "lab"}, "admin"); err != nil {
		t.Fatal(err)
	}
	for _, member := range []string{"alice", "bob"} {
		if err := db.SetGroupMember(ctx, platform, "lab", member, "member"); err != nil {
			t.Fatal(err)
		}
	}
	a := createArtifact(t, db, "alice", "group/lab", "dataset", "shared", "First", "nlp")
	// Another member of the group may read the artifact but not change it.
	if _, err := db.UpdateArtifact(ctx, "bob", a.ID, api.ArtifactPatch{Description: ptr.To("Not mine")}); err == nil ||
		!strings.Contains(err.Error(), "artifact is unavailable") {
		t.Fatalf("another member changed the artifact: %v", err)
	}
	// The group's administrator manages what a member created.
	if err := db.SetGroupMember(ctx, platform, "lab", "carol", "admin"); err != nil {
		t.Fatal(err)
	}
	if updated, err := db.UpdateArtifact(ctx, "carol", a.ID, api.ArtifactPatch{Description: ptr.To("Administered")}); err != nil ||
		!updated.Owned || updated.Description != "Administered" {
		t.Fatalf("group administrator update = %+v, %v", updated, err)
	}
	updated, err := db.UpdateArtifact(ctx, "alice", a.ID, api.ArtifactPatch{Description: ptr.To("Payments 2019-2024\nready")})
	if err != nil || updated.Description != "Payments 2019-2024\nready" || !slices.Equal(updated.Tags, []string{"nlp"}) ||
		!updated.Owned || len(updated.Versions) != 1 {
		t.Fatalf("description update = %+v, %v", updated, err)
	}
	if updated, err = db.UpdateArtifact(ctx, "alice", a.ID, api.ArtifactPatch{Tags: []string{"nlp", "finance"}}); err != nil ||
		updated.Description != "Payments 2019-2024\nready" || !slices.Equal(updated.Tags, []string{"nlp", "finance"}) {
		t.Fatalf("tags update = %+v, %v", updated, err)
	}
	if rows, total := artifactPage(t, db, "alice", "lab", api.ArtifactListOptions{Tag: "FINANCE"}); total != 1 || len(rows) != 1 {
		t.Fatalf("tag search after the update = %q, %d", artifactNames(rows), total)
	}
	if updated, err = db.UpdateArtifact(ctx, "alice", a.ID, api.ArtifactPatch{Tags: []string{}}); err != nil || updated.Tags == nil || len(updated.Tags) != 0 ||
		updated.Description != "Payments 2019-2024\nready" {
		t.Fatalf("tags removal = %+v, %v", updated, err)
	}
	if _, total := artifactPage(t, db, "alice", "lab", api.ArtifactListOptions{Tag: "nlp"}); total != 0 {
		t.Fatalf("a removed tag still matches %d artifacts", total)
	}
	own := createArtifact(t, db, "bob", "bob", "model", "weights", "")
	if updated, err = db.UpdateArtifact(ctx, "bob", own.ID, api.ArtifactPatch{Tags: []string{"llm"}}); err != nil || !slices.Equal(updated.Tags, []string{"llm"}) {
		t.Fatalf("personal artifact update = %+v, %v", updated, err)
	}
	// The creator loses the artifact with the membership that made it reachable.
	if err := db.RemoveGroupMember(ctx, platform, "lab", "alice"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.UpdateArtifact(ctx, "alice", a.ID, api.ArtifactPatch{Description: ptr.To("later")}); err == nil ||
		!strings.Contains(err.Error(), "artifact is unavailable") {
		t.Fatalf("a former member changed the artifact: %v", err)
	}
	if _, err := db.UpdateArtifact(ctx, "bob", "missing", api.ArtifactPatch{}); err == nil {
		t.Fatal("updated a missing artifact")
	}
}

func TestArtifactPublicationPolicy(t *testing.T) {
	ctx := t.Context()
	db, err := Open(ctx, "sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	owner, err := db.UpsertIdentity(ctx, api.UserInfo{Issuer: "test", Subject: "alice", Username: "alice"}, true, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	a, _, err := db.CreateArtifact(ctx, owner.ID, "alice", "dataset", "training", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	for version, expected := range []string{"rejected", "copying", "copying"} {
		n := version + 1
		if n > 1 {
			if _, err := db.AddArtifactVersion(ctx, owner.ID, a.ID); err != nil {
				t.Fatal(err)
			}
		}
		if n == 3 {
			if err := db.SetPublicApproval(ctx, false, "admin"); err != nil {
				t.Fatal(err)
			}
		}
		v, err := db.RequestPublication(ctx, "another-admin", a.ID, n, true, true)
		if err != nil {
			t.Fatal(err)
		}
		if n < 3 {
			if v.Status != "pending_approval" {
				t.Fatalf("default status = %s", v.Status)
			}
			v, err = db.DecidePublication(ctx, v.ID, "admin", n == 2)
			if err != nil {
				t.Fatal(err)
			}
		}
		if v.Status != expected {
			t.Fatalf("v%d status = %s, want %s", n, v.Status, expected)
		}
	}
	copies, err := db.ArtifactCopies(ctx, "copying")
	if err != nil || len(copies) != 2 {
		t.Fatalf("copy queue: %v, %v", copies, err)
	}
	copy := copies[0]
	if err := db.FinishArtifactCopy(ctx, copy.ID, copy.Attempt, false, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := db.RequestPublication(ctx, owner.ID, a.ID, copy.Version, true, false); err != nil {
		t.Fatal(err)
	}
	if err := db.FinishArtifactCopy(ctx, copy.ID, copy.Attempt, true, 0); err != nil {
		t.Fatal(err)
	}
	copies, err = db.ArtifactCopies(ctx, "copying")
	if err != nil || len(copies) != 2 || copies[0].Attempt != copy.Attempt+1 {
		t.Fatalf("retry queue: %v, %v", copies, err)
	}
}

func TestSaveJobArtifactVersions(t *testing.T) {
	ctx := t.Context()
	db := groupStore(t)
	platform := api.UserInfo{Role: "admin"}
	if _, err := db.CreateGroup(ctx, api.CreateGroupRequest{DisplayName: "lab"}, "admin"); err != nil {
		t.Fatal(err)
	}
	for _, member := range []string{"alice", "bob", "carol"} {
		if err := db.SetGroupMember(ctx, platform, "lab", member, "member"); err != nil {
			t.Fatal(err)
		}
	}
	save := JobArtifactSave{TenantID: "alice", Group: "lab", Owner: "alice", Type: "model", Name: "weights", Source: "workspace:runs/train/one",
		Description: "Run one", Tags: []string{"llm"}}
	keyed := func(key, job string) JobArtifactSave {
		s := save
		s.Key, s.JobUID = key, job
		return s
	}
	// A save that creates the artifact stores the description and tags with it.
	first, err := db.SaveJobArtifact(ctx, keyed("first", "job-1"))
	if err != nil || first.Version != 1 || first.Status != "private" || first.ArtifactID == "" ||
		!reflect.DeepEqual(first.Import, &api.ArtifactImportState{Status: "importing", JobUID: "job-1"}) {
		t.Fatalf("first save = %+v, %v", first, err)
	}
	if items, _ := artifactPage(t, db, "alice", "lab", api.ArtifactListOptions{Type: "model"}); len(items) != 1 ||
		items[0].Description != "Run one" || !slices.Equal(items[0].Tags, []string{"llm"}) {
		t.Fatalf("artifact the first save created = %+v", items)
	}
	second, err := db.SaveJobArtifact(ctx, keyed("second", "job-2"))
	if err != nil || second.ArtifactID != first.ArtifactID || second.Version != 2 || second.Import.JobUID != "job-2" {
		t.Fatalf("second save = %+v, %v", second, err)
	}

	// A retry returns the version the first request stored and adds none.
	for range 2 {
		if v, err := db.SaveJobArtifact(ctx, keyed("first", "job-1")); err != nil || v.ID != first.ID {
			t.Fatalf("retry = %+v, %v, want version %s", v, err, first.ID)
		}
	}
	if stored, found, err := db.SavedJobArtifact(ctx, keyed("first", "job-1")); err != nil || !found || stored.ID != first.ID {
		t.Fatalf("stored save = %+v, %v, found %t", stored, err, found)
	}
	renamed, retyped := keyed("first", "job-1"), keyed("first", "job-1")
	renamed.Name, retyped.Type = "other", "dataset"
	for _, other := range []JobArtifactSave{keyed("first", "job-9"), renamed, retyped} {
		if _, err := db.SaveJobArtifact(ctx, other); errorCode(err) != "CONFLICT" {
			t.Errorf("key reused for %+v: %v, want CONFLICT", other, err)
		}
	}
	foreign := keyed("first", "job-1")
	foreign.TenantID = "bob"
	if _, found, err := db.SavedJobArtifact(ctx, foreign); err != nil || found {
		t.Fatalf("another tenant found the save: %v, found %t", err, found)
	}

	imports, err := db.ArtifactImports(ctx)
	if err != nil || len(imports) != 2 || imports[0].ID != first.ID || imports[1].ID != second.ID ||
		imports[0].TenantID != "alice" || imports[0].Namespace != "u-alice" || imports[0].Group != "lab" || imports[0].Source != save.Source {
		t.Fatalf("imports = %+v, %v", imports, err)
	}
	const failure = "BackoffLimitExceeded: Job has reached the specified backoff limit"
	if err := db.FinishArtifactImport(ctx, first.ID, false, failure, 0); err != nil {
		t.Fatal(err)
	}
	// An import ends once: a late success does not overwrite its recorded failure.
	if err := db.FinishArtifactImport(ctx, first.ID, true, "", 0); err != nil {
		t.Fatal(err)
	}
	if err := db.FinishArtifactImport(ctx, second.ID, true, "", 0); err != nil {
		t.Fatal(err)
	}
	// The listing reports the import state of each version.
	if items, _ := artifactPage(t, db, "alice", "lab", api.ArtifactListOptions{Type: "model"}); len(items) != 1 || len(items[0].Versions) != 2 ||
		!reflect.DeepEqual(items[0].Versions[0].Import, &api.ArtifactImportState{Status: "failed", Error: failure, JobUID: "job-1"}) ||
		!reflect.DeepEqual(items[0].Versions[1].Import, &api.ArtifactImportState{Status: "imported", JobUID: "job-2"}) {
		t.Fatalf("listing = %+v", items)
	}
	if imports, err = db.ArtifactImports(ctx); err != nil || len(imports) != 0 {
		t.Fatalf("finished imports stay queued: %+v, %v", imports, err)
	}

	// Publication and deletion wait for the import of each version to end.
	third, err := db.SaveJobArtifact(ctx, keyed("third", "job-3"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.RequestPublication(ctx, "alice", first.ArtifactID, 1, false, false); errorCode(err) != "CONFLICT" {
		t.Errorf("published a version whose import failed: %v", err)
	}
	if _, err := db.RequestPublication(ctx, "alice", first.ArtifactID, 3, false, false); errorCode(err) != "CONFLICT" {
		t.Errorf("published a version that is still importing: %v", err)
	}
	if err := db.DeleteArtifact(ctx, "alice", first.ArtifactID, false); errorCode(err) != "CONFLICT" {
		t.Errorf("deleted an artifact with an import in progress: %v", err)
	}
	if err := db.FinishArtifactImport(ctx, third.ID, true, "", 0); err != nil {
		t.Fatal(err)
	}
	if v, err := db.RequestPublication(ctx, "alice", first.ArtifactID, 2, false, false); err != nil || v.Status != "copying" {
		t.Fatalf("publication of an imported version = %+v, %v", v, err)
	}

	// Only the tenant that created an artifact adds versions to it, and a refused save leaves its key unused.
	if _, _, err := db.CreateArtifact(ctx, "bob", "group/lab", "dataset", "shared", "", nil); err != nil {
		t.Fatal(err)
	}
	refused := JobArtifactSave{TenantID: "alice", Key: "refused", JobUID: "job-4", Group: "lab", Owner: "group/lab", Type: "dataset", Name: "shared"}
	if _, err := db.SaveJobArtifact(ctx, refused); errorCode(err) != "FORBIDDEN" {
		t.Fatalf("save into another member's artifact = %v, want FORBIDDEN", err)
	}
	refused.Owner, refused.Type, refused.Name = "alice", "model", "weights"
	fourth, err := db.SaveJobArtifact(ctx, refused)
	if err != nil || fourth.Version != 4 {
		t.Fatalf("save with the key of a refused request = %+v, %v, want v4", fourth, err)
	}
	// A name belongs to one artifact, whatever type a later save names.
	dataset := keyed("dataset", "job-5")
	dataset.Type = "dataset"
	if _, err := db.SaveJobArtifact(ctx, dataset); errorCode(err) != "CONFLICT" {
		t.Fatalf("save of a dataset under a model's name = %v, want CONFLICT", err)
	}
	if err := db.FinishArtifactImport(ctx, fourth.ID, true, "", 0); err != nil {
		t.Fatal(err)
	}
	if err := db.FinishArtifactCopy(ctx, second.ID, 1, true, 0); err != nil {
		t.Fatal(err)
	}
	if err := db.DeleteArtifact(ctx, "alice", first.ArtifactID, false); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SaveJobArtifact(ctx, keyed("deleted", "job-6")); errorCode(err) != "CONFLICT" {
		t.Fatalf("save under the name of a deleted artifact = %v, want CONFLICT", err)
	}
}

// A delete that waits for the lock a save holds on an artifact must still see the import the save
// commits. It runs as a real race on PostgreSQL; SQLite serializes it on its single connection.
func TestDeleteArtifactWaitsForConcurrentSave(t *testing.T) {
	ctx := t.Context()
	db := groupStore(t)
	warmPool(ctx, t, db, 3)
	a, _, err := db.CreateArtifact(ctx, "alice", "alice", "model", "weights", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	first, err := db.SaveJobArtifact(ctx, JobArtifactSave{TenantID: "alice", Key: "first", JobUID: "job-1", Owner: "alice", Type: "model", Name: "weights"})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.FinishArtifactImport(ctx, first.ID, true, "", 0); err != nil {
		t.Fatal(err)
	}
	// Hold the artifact row as a save does, with its version and import allocated but not committed.
	tx, err := db.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	pending := api.ArtifactVersion{ID: uuid.NewString(), Owner: "alice", Name: "weights", Type: "model", Status: "private"}
	if err := db.saveJobArtifact(ctx, tx, &pending, JobArtifactSave{TenantID: "alice", Key: "second", JobUID: "job-2", Owner: "alice", Type: "model", Name: "weights"}); err != nil {
		t.Fatal(err)
	}
	deleted := make(chan error, 1)
	go func() { deleted <- db.DeleteArtifact(ctx, "alice", a.ID, false) }()
	if db.postgres {
		// Only a statement after the lock takes a snapshot that includes what the save commits.
		for deadline := time.Now().Add(5 * time.Second); ; {
			var waiting int
			err := db.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM pg_stat_activity WHERE wait_event_type='Lock' AND query LIKE 'UPDATE artifacts%SET deleted=TRUE%'`).Scan(&waiting)
			if err != nil {
				t.Fatal(err)
			}
			if waiting > 0 {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("the delete never waited for the artifact row")
			}
			time.Sleep(10 * time.Millisecond)
		}
	} else {
		time.Sleep(50 * time.Millisecond)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-deleted; errorCode(err) != "CONFLICT" {
		t.Fatalf("delete while a save commits an import = %v, want CONFLICT", err)
	}
	if imports, err := db.ArtifactImports(ctx); err != nil || len(imports) != 1 || imports[0].ID != pending.ID {
		t.Fatalf("imports after the delete = %+v, %v, want the save's version %s", imports, err, pending.ID)
	}
	// The artifact survived: the next save is its version after the committed one.
	if v, err := db.SaveJobArtifact(ctx, JobArtifactSave{TenantID: "alice", Key: "third", JobUID: "job-3", Owner: "alice", Type: "model", Name: "weights"}); err != nil || v.Version != pending.Version+1 {
		t.Fatalf("save after the refused delete = %+v, %v, want v%d", v, err, pending.Version+1)
	}
}

// warmPool opens a connection per racing transaction beforehand. On a cold pool the second
// transaction only starts after the first has committed, and the two never overlap.
func warmPool(ctx context.Context, t *testing.T, db *Store, connections int) {
	t.Helper()
	var wg sync.WaitGroup
	for range connections {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := db.db.PingContext(ctx); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
}

func TestSaveJobArtifactConcurrentSaves(t *testing.T) {
	ctx := t.Context()
	db := groupStore(t)
	const saves = 12
	warmPool(ctx, t, db, saves)
	for _, race := range []struct {
		name, artifact, key string
		saves, versions     int
	}{
		{"same key, new artifact", "model-a", "one-key", saves, 1},
		{"same key, next version", "model-a", "two-key", saves, 2},
		{"distinct keys, new artifact", "model-b", "", 2, 2},
	} {
		t.Run(race.name, func(t *testing.T) {
			results := make([]api.ArtifactVersion, race.saves)
			failures := make([]error, race.saves)
			var wg sync.WaitGroup
			for i := range race.saves {
				wg.Add(1)
				go func() {
					defer wg.Done()
					key := race.key
					if key == "" {
						key = "key-" + string(rune('a'+i))
					}
					results[i], failures[i] = db.SaveJobArtifact(ctx, JobArtifactSave{
						TenantID: "alice", Key: key, JobUID: "job", Group: "lab", Owner: "alice", Type: "model", Name: race.artifact,
					})
				}()
			}
			wg.Wait()
			failed := false
			for i, err := range failures {
				if err != nil {
					t.Errorf("save %d: %v", i, err)
					failed = true
				}
			}
			if failed {
				return
			}
			if race.key != "" && slices.ContainsFunc(results[1:], func(v api.ArtifactVersion) bool { return v.ID != results[0].ID }) {
				t.Errorf("retries of one key stored several versions: %v", results)
			}
			items, _ := artifactPage(t, db, "alice", "lab", api.ArtifactListOptions{Type: "model"})
			var versions []int
			for _, item := range items {
				if item.Name == race.artifact {
					for _, v := range item.Versions {
						versions = append(versions, v.Version)
					}
				}
			}
			if want := []int{1, 2}[:race.versions]; !slices.Equal(versions, want) {
				t.Errorf("%s ended with versions %v, want %v", race.artifact, versions, want)
			}
		})
	}
}

func TestArtifactLifecycleChanges(t *testing.T) {
	ctx := t.Context()
	db := groupStore(t)
	a := createArtifact(t, db, "alice", "alice", "dataset", "shared", "", "lab")
	// A pending request withdraws back to private.
	if _, err := db.RequestPublication(ctx, "alice", a.ID, 1, true, false); err != nil {
		t.Fatal(err)
	}
	v, err := db.WithdrawArtifactVersion(ctx, "alice", a.ID, 1)
	if err != nil || v.Status != "private" {
		t.Fatalf("withdraw = %+v, %v", v, err)
	}
	// Withdrawing a private version is a conflict.
	if _, err := db.WithdrawArtifactVersion(ctx, "alice", a.ID, 1); err == nil {
		t.Fatal("withdrew a private version")
	}
	// An approved version unpublishes the whole artifact; its copy stays on disk by design.
	publish(t, db, "alice", a.ID, 1)
	if err := db.UnpublishArtifact(ctx, "bob", a.ID, false); err == nil {
		t.Fatal("a stranger unpublished the artifact")
	}
	if err := db.UnpublishArtifact(ctx, "alice", a.ID, false); err != nil {
		t.Fatal(err)
	}
	page, _ := artifactPage(t, db, "alice", "lab", api.ArtifactListOptions{Visibility: api.ArtifactPublic})
	if len(page) != 0 {
		t.Fatalf("unpublished artifact still public: %q", artifactNames(page))
	}
	// A second version fills, then deletes: the number is never reused, so the next version is 3.
	if _, err := db.AddArtifactVersion(ctx, "alice", a.ID); err != nil {
		t.Fatal(err)
	}
	if err := db.DeleteArtifactVersion(ctx, "alice", a.ID, 2); err != nil {
		t.Fatal(err)
	}
	v3, err := db.AddArtifactVersion(ctx, "alice", a.ID)
	if err != nil || v3.Version != 3 {
		t.Fatalf("version after a delete = %+v, %v", v3, err)
	}
	if err := db.DeleteArtifactVersion(ctx, "alice", a.ID, 2); err == nil {
		t.Fatal("deleted a version twice")
	}
	// Approving takes the version out of deletion's reach.
	publish(t, db, "alice", a.ID, 3)
	if err := db.DeleteArtifactVersion(ctx, "alice", a.ID, 3); err == nil {
		t.Fatal("deleted an approved version")
	}
	// A platform admin who is neither owner nor group admin unpublishes too.
	if err := db.UnpublishArtifact(ctx, "bob", a.ID, true); err != nil {
		t.Fatalf("admin unpublish = %v", err)
	}
	// The whole artifact deletion still works.
	if err := db.DeleteArtifact(ctx, "alice", a.ID, false); err != nil {
		t.Fatal(err)
	}
}
