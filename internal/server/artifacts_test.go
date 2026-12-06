package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/auth"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/k8s"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/store"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/tenant"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	"k8s.io/apimachinery/pkg/runtime"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
)

type artifactServe func(method, path, user, body string) *httptest.ResponseRecorder

// artifactAPI serves the artifact endpoints with the configured datasets `open` for every group
// and `credit` for the lab group only.
func artifactAPI(t *testing.T) (*store.Store, artifactServe) {
	t.Helper()
	cfg, err := config.Load("../../configs/server.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	cfg.StoragePool.SharedStorageClass = "shared"
	cfg.Datasets = []config.Dataset{
		{DatasetInfo: api.DatasetInfo{Name: "open", MountPath: "/data/open", Description: "Public corpus"},
			PVCName: "dataset-open", StorageClass: "shared-readonly", AllowedGroups: []string{"*"}},
		{DatasetInfo: api.DatasetInfo{Name: "credit", MountPath: "/data/credit"},
			PVCName: "dataset-credit", StorageClass: "shared-readonly", AllowedGroups: []string{"lab"}},
	}
	cfg.Auth.DevStaticTokens = map[string]string{"fixture-alice": "alice", "fixture-bob": "bob", "fixture-carol": "carol"}
	verifier, err := auth.NewStaticVerifier(cfg.Auth)
	if err != nil {
		t.Fatal(err)
	}
	db := phase4Store(t)
	client := fake.NewSimpleClientset()
	dyn := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme())
	h := New(cfg, verifier, tenant.New(client, dyn, cfg), k8s.New(client, dyn, cfg), nil, nil, Options{Store: db})
	return db, func(method, path, user, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer fixture-"+user)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
}

// artifactLabels reads a page and lists its artifacts as owner/name with the total.
func artifactLabels(t *testing.T, w *httptest.ResponseRecorder) ([]string, int) {
	t.Helper()
	var page api.ArtifactPage
	if err := json.Unmarshal(w.Body.Bytes(), &page); err != nil || w.Code != http.StatusOK {
		t.Fatalf("page %d %s: %v", w.Code, w.Body, err)
	}
	names := make([]string, 0, len(page.Artifacts))
	for _, a := range page.Artifacts {
		names = append(names, a.Owner+"/"+a.Name)
	}
	return names, page.Total
}

func TestArtifactListingActsUnderOneGroupAndSearchesOnlyWhatTheCallerMaySee(t *testing.T) {
	ctx := t.Context()
	db, serve := artifactAPI(t)
	alice := joinGroup(t, db, "alice", "lab")
	bob := joinGroup(t, db, "bob", "other")
	joinGroup(t, db, "carol", "third")
	seed := func(tenantID, owner, kind, name, description string, tags ...string) api.Artifact {
		t.Helper()
		a, _, err := db.CreateArtifact(ctx, tenantID, owner, kind, name, description, tags)
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	seed(alice.ID, "alice", "dataset", "credit", "Payments", "finance")
	seed(alice.ID, "alice", "model", "credit-score", "", "ml", "finance")
	seed(alice.ID, "alice", "dataset", "secret-plan", "")
	seed(alice.ID, "group/lab", "dataset", "team-data", "", "lab")
	seed(bob.ID, "bob", "dataset", "credit-risk", "", "finance")
	for _, corpus := range []api.Artifact{
		seed(bob.ID, "bob", "dataset", "shared-corpus", "", "public"),
		seed(bob.ID, "group/other", "dataset", "notes", "", "lab"),
	} {
		v, err := db.RequestPublication(ctx, bob.ID, corpus.ID, 1, false, false)
		if err != nil {
			t.Fatal(err)
		}
		if err := db.FinishArtifactCopy(ctx, v.ID, 1, true, 0); err != nil {
			t.Fatal(err)
		}
	}
	// Alice also belongs to Bob's group, whose approved artifact belongs to that group's listing.
	if err := db.SetGroupMember(ctx, api.UserInfo{Role: "admin"}, "other", alice.ID, "member"); err != nil {
		t.Fatal(err)
	}

	// The listing acts under one group, configured datasets first. Another tenant's private
	// artifact, another group's artifact, the caller's own other group included, and a dataset
	// outside the group's allowlist match no search and fill no page.
	for _, tc := range []struct {
		user, query string
		want        []string
	}{
		{"alice", "", []string{"public/open", "public/credit", "alice/credit", "alice/credit-score", "alice/secret-plan", "bob/shared-corpus", "group/lab/team-data"}},
		{"bob", "", []string{"public/open", "bob/credit-risk", "bob/shared-corpus", "group/other/notes"}},
		{"carol", "", []string{"public/open", "bob/shared-corpus"}},
		{"alice", "q=credit", []string{"public/credit", "alice/credit", "alice/credit-score"}},
		{"bob", "q=credit", []string{"bob/credit-risk"}},
		{"carol", "q=credit", nil},
		{"alice", "q=credit-risk", nil},
		{"bob", "q=secret-plan", nil},
		{"alice", "q=team-data", []string{"group/lab/team-data"}},
		{"bob", "q=team-data", nil},
		{"alice", "q=notes", nil},
		// Search wildcards are literal: no name contains "_" or "%".
		{"alice", "q=_", nil},
		{"alice", "q=%25", nil},
		{"alice", "tag=Finance", []string{"alice/credit", "alice/credit-score"}},
		{"bob", "tag=finance", []string{"bob/credit-risk"}},
		{"carol", "tag=finance", nil},
		{"alice", "tag=ml&type=dataset", nil},
		{"alice", "tag=lab&visibility=group", []string{"group/lab/team-data"}},
		{"alice", "visibility=public", []string{"public/open", "public/credit", "bob/shared-corpus"}},
		{"bob", "visibility=public", []string{"public/open", "bob/shared-corpus"}},
		{"alice", "visibility=private", []string{"alice/credit", "alice/credit-score", "alice/secret-plan"}},
		{"alice", "visibility=group", []string{"group/lab/team-data"}},
		{"bob", "visibility=group", []string{"group/other/notes"}},
		{"bob", "tag=lab&visibility=group", []string{"group/other/notes"}},
		{"alice", "type=model", []string{"alice/credit-score"}},
		{"alice", "type=model&q=credit", []string{"alice/credit-score"}},
		// Named as the group, the caller's other group lists its own artifact and datasets.
		{"alice", "group=other", []string{"public/open", "alice/credit", "alice/credit-score", "alice/secret-plan", "bob/shared-corpus", "group/other/notes"}},
		{"alice", "group=other&q=notes", []string{"group/other/notes"}},
		{"alice", "group=other&tag=lab&visibility=group", []string{"group/other/notes"}},
	} {
		t.Run(tc.user+"?"+tc.query, func(t *testing.T) {
			names, total := artifactLabels(t, serve("GET", "/api/v1/artifacts?"+tc.query, tc.user, ""))
			if total != len(tc.want) || !slices.Equal(names, tc.want) {
				t.Fatalf("page = %q, total %d, want %q", names, total, tc.want)
			}
		})
	}
	// A row carries what a detail view and the by-version operations need.
	var rows api.ArtifactPage
	if err := json.Unmarshal(serve("GET", "/api/v1/artifacts?type=dataset", "alice", "").Body.Bytes(), &rows); err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(rows.Artifacts, func(a api.Artifact) bool { return a.Owner == "alice" && a.Name == "credit" })
	if i < 0 || rows.Artifacts[i].Description != "Payments" || !slices.Equal(rows.Artifacts[i].Tags, []string{"finance"}) ||
		!rows.Artifacts[i].Owned || len(rows.Artifacts[i].Versions) != 1 || rows.Artifacts[i].Versions[0].Status != "private" ||
		rows.Artifacts[0].Description != "Public corpus" || rows.Artifacts[0].Tags == nil {
		t.Fatalf("rows = %+v", rows.Artifacts)
	}

	// A page is a window over the same artifacts as the unfiltered listing.
	for _, tc := range []struct {
		user, query string
		want        []string
		total       int
	}{
		{"alice", "limit=3&offset=0", []string{"public/open", "public/credit", "alice/credit"}, 7},
		{"alice", "limit=3&offset=2", []string{"alice/credit", "alice/credit-score", "alice/secret-plan"}, 7},
		{"alice", "limit=3&offset=6", []string{"group/lab/team-data"}, 7},
		{"alice", "limit=3&offset=9", nil, 7},
		{"alice", "limit=1&offset=1", []string{"public/credit"}, 7},
		{"alice", "q=credit&limit=2&offset=1", []string{"alice/credit", "alice/credit-score"}, 3},
		{"alice", "q=credit&limit=1&offset=0", []string{"public/credit"}, 3},
		{"bob", "q=credit&limit=1&offset=0", []string{"bob/credit-risk"}, 1},
		{"bob", "q=credit&limit=1&offset=1", nil, 1},
	} {
		names, total := artifactLabels(t, serve("GET", "/api/v1/artifacts?"+tc.query, tc.user, ""))
		if total != tc.total || !slices.Equal(names, tc.want) {
			t.Errorf("%s?%s = %q, total %d, want %q of %d", tc.user, tc.query, names, total, tc.want, tc.total)
		}
	}
	for query, message := range map[string]string{
		"visibility=hidden": "visibility must be", "type=video": "type must be",
		"limit=0": "invalid limit", "limit=501": "invalid limit", "limit=x": "invalid limit", "offset=-1": "invalid offset",
	} {
		if w := serve("GET", "/api/v1/artifacts?"+query, "alice", ""); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), message) {
			t.Errorf("?%s = %d %s, want 400 with %q", query, w.Code, w.Body, message)
		}
	}
	if w := serve("GET", "/api/v1/artifacts?group=third", "alice", ""); w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), "group not found") {
		t.Fatalf("listing under another group = %d %s", w.Code, w.Body)
	}
}

func TestArtifactMetadataEndpoints(t *testing.T) {
	db, serve := artifactAPI(t)
	joinGroup(t, db, "alice", "lab")
	joinGroup(t, db, "bob", "other")
	joinGroup(t, db, "carol", "third")
	create := func(body string) *httptest.ResponseRecorder { return serve("POST", "/api/v1/artifacts", "alice", body) }
	long := strings.Repeat("字", k8s.MaxArtifactDescription+1)

	w := create(`{"name":"tagged","type":"dataset","description":"  Tagged data ","tags":["NLP","llm","nlp"]}`)
	var a api.Artifact
	if err := json.Unmarshal(w.Body.Bytes(), &a); err != nil || w.Code != http.StatusCreated || a.Description != "Tagged data" ||
		!slices.Equal(a.Tags, []string{"llm", "nlp"}) {
		t.Fatalf("create = %d %s, %v", w.Code, w.Body, err)
	}
	for body, message := range map[string]string{
		`{"name":"bad","type":"dataset","tags":["bad tag"]}`:                                                                           "tags must be RFC 1123 labels",
		`{"name":"bad","type":"dataset","tags":["a","b","c","d","e","f","g","h","i","j","k","l","m","n","o","p","q","r","s","t","u"]}`: "at most 20 tags",
		`{"name":"bad","type":"dataset","description":"line\u0000"}`:                                                                   "description must be plain text",
		`{"name":"bad","type":"dataset","description":"` + long + `"}`:                                                                 "description must be plain text",
	} {
		if w := create(body); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), message) {
			t.Errorf("create %s = %d %s, want 400 with %q", body[:min(len(body), 60)], w.Code, w.Body, message)
		}
	}
	// Its tags make the artifact searchable, for its creator until a version is approved.
	if _, total := artifactLabels(t, serve("GET", "/api/v1/artifacts?tag=nlp", "alice", "")); total != 1 {
		t.Fatalf("tag search found %d artifacts", total)
	}
	if _, total := artifactLabels(t, serve("GET", "/api/v1/artifacts?tag=nlp", "bob", "")); total != 0 {
		t.Fatalf("a tag search reached another tenant's private artifact %d times", total)
	}

	// Only the creator changes the metadata, and only the fields the patch names.
	path := "/api/v1/artifacts/" + a.ID
	patch := func(body string) api.Artifact {
		t.Helper()
		w := serve("PATCH", path, "alice", body)
		var out api.Artifact
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || w.Code != http.StatusOK {
			t.Fatalf("PATCH %s = %d %s, %v", body, w.Code, w.Body, err)
		}
		return out
	}
	if w := serve("PATCH", path, "bob", `{"description":"Not mine"}`); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "artifact is unavailable") {
		t.Fatalf("another tenant changed the artifact: %d %s", w.Code, w.Body)
	}
	if w := serve("PATCH", path, "alice", `{"name":"renamed"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("patching the name = %d %s", w.Code, w.Body)
	}
	for body, message := range map[string]string{
		`{"tags":["bad tag"]}`:           "tags must be RFC 1123 labels",
		`{"description":"` + long + `"}`: "description must be plain text",
	} {
		if w := serve("PATCH", path, "alice", body); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), message) {
			t.Errorf("PATCH %s = %d %s, want 400 with %q", body[:min(len(body), 40)], w.Code, w.Body, message)
		}
	}
	// A configured dataset is not part of the registry.
	if w := serve("PATCH", "/api/v1/artifacts/static-open", "alice", `{"tags":["x"]}`); w.Code != http.StatusConflict {
		t.Fatalf("changed a configured dataset: %d %s", w.Code, w.Body)
	}
	if a := patch(`{"description":"Changed","tags":["Finance"]}`); a.Description != "Changed" || !slices.Equal(a.Tags, []string{"finance"}) {
		t.Fatalf("patch = %+v", a)
	}
	if a := patch(`{"tags":[]}`); a.Tags == nil || len(a.Tags) != 0 || a.Description != "Changed" || len(a.Versions) != 1 {
		t.Fatalf("tags removal = %+v", a)
	}
	if a := patch(`{}`); a.Description != "Changed" || len(a.Tags) != 0 {
		t.Fatalf("empty patch = %+v", a)
	}

	// One artifact reads under the rule of the listing.
	w = serve("GET", path, "alice", "")
	var read api.Artifact
	if err := json.Unmarshal(w.Body.Bytes(), &read); err != nil || w.Code != http.StatusOK || read.Description != "Changed" || len(read.Versions) != 1 {
		t.Fatalf("read = %d %s, %v", w.Code, w.Body, err)
	}
	if w := serve("GET", path, "bob", ""); w.Code != http.StatusNotFound {
		t.Fatalf("another tenant read a private artifact: %d %s", w.Code, w.Body)
	}
	if w := serve("GET", "/api/v1/artifacts/static-open", "carol", ""); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"owner":"public"`) {
		t.Fatalf("configured dataset = %d %s", w.Code, w.Body)
	}
	if w := serve("GET", "/api/v1/artifacts/missing", "alice", ""); w.Code != http.StatusNotFound {
		t.Fatalf("missing artifact = %d %s", w.Code, w.Body)
	}
}
