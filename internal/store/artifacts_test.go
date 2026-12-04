package store

import (
	"database/sql"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	"k8s.io/utils/ptr"
)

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
	if err := db.FinishArtifactCopy(t.Context(), v.ID, 1, true); err != nil {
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
	// Carol belongs to both groups. Each listing holds its own group's artifacts, even the
	// one Carol created in the other group, beside the personal and public artifacts.
	if rows, _ := artifactPage(t, db, "carol", "lab", all); !slices.Equal(artifactNames(rows), personal) {
		t.Fatalf("carol's lab page = %q", artifactNames(rows))
	}
	if rows, _ := artifactPage(t, db, "carol", "other", all); !slices.Equal(artifactNames(rows), append(slices.Clone(personal),
		"group/other/notes [v1:private owned]", "group/other/team [v1:approved]")) {
		t.Fatalf("carol's other page = %q", artifactNames(rows))
	}
	// A private version of a group artifact reaches the other members only once it is approved.
	publish(t, db, "alice", shared.ID, 1)
	if rows, _ := artifactPage(t, db, "carol", "lab", all); !slices.Equal(artifactNames(rows), append(slices.Clone(personal),
		"group/lab/shared [v1:approved]")) {
		t.Fatalf("carol's lab page after the group publication = %q", artifactNames(rows))
	}
	if rows, _ := artifactPage(t, db, "bob", "other", all); !slices.Equal(artifactNames(rows), []string{
		"alice/released [v1:approved]", "bob/alpha [v1:private owned]", "bob/open [v1:approved owned]", "group/other/team [v1:approved owned]",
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
	if err := db.FinishArtifactCopy(ctx, copy.ID, copy.Attempt, false); err != nil {
		t.Fatal(err)
	}
	if _, err := db.RequestPublication(ctx, owner.ID, a.ID, copy.Version, true, false); err != nil {
		t.Fatal(err)
	}
	if err := db.FinishArtifactCopy(ctx, copy.ID, copy.Attempt, true); err != nil {
		t.Fatal(err)
	}
	copies, err = db.ArtifactCopies(ctx, "copying")
	if err != nil || len(copies) != 2 || copies[0].Attempt != copy.Attempt+1 {
		t.Fatalf("retry queue: %v, %v", copies, err)
	}
}
