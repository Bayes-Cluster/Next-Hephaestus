package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"

	heph "github.com/Bayes-Cluster/Next-Hephaestus/internal/client"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	"github.com/spf13/cobra"
)

type artifactTestTransport func(*http.Request) (*http.Response, error)

func (f artifactTestTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestArtifactRejectsBlankGroupBeforeClient(t *testing.T) {
	for _, args := range [][]string{{"publish", "data"}, {"create", "data", "--new-version"}, {"delete", "data"}} {
		for _, group := range []string{"", " \t "} {
			t.Run(args[0]+"/"+strconv.Quote(group), func(t *testing.T) {
				cmd := artifactCommand(func() (*heph.Client, error) {
					t.Fatal("client initialized before rejecting blank --group")
					return nil, nil
				})
				cmd.SetArgs(append(append([]string{}, args...), "--group="+group))
				if err := cmd.Execute(); err == nil || err.Error() != "--group must not be empty or whitespace" {
					t.Fatalf("unexpected error: %v", err)
				}
			})
		}
	}
}

func TestArtifactGroupResolution(t *testing.T) {
	transport := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = transport })
	http.DefaultTransport = artifactTestTransport(func(r *http.Request) (*http.Response, error) {
		w := httptest.NewRecorder()
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/api/v1/artifacts" {
			_ = json.NewEncoder(w).Encode(api.ArtifactPage{Artifacts: []api.Artifact{
				{ID: "personal", Name: "data", Owner: "alice", Owned: true},
				{ID: "a", Name: "training", Owner: "group/A", Owned: true},
				{ID: "b", Name: "data", Owner: "group/B", Owned: true},
				{ID: "peer", Name: "shared", Owner: "group/A"},
			}, Total: 4})
			return w.Result(), nil
		}
		_ = json.NewEncoder(w).Encode(api.UserInfo{Namespace: "u-alice"})
		return w.Result(), nil
	})
	c, err := heph.NewClient("http://fixture.test", nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ group, ref, id string }{
		{"A", "training", "a"}, {"A", "a", "a"}, {"B", "data", "b"},
		{"A", "data", ""}, {"A", "personal", ""}, {"A", "b", ""},
		{"A", "peer", ""}, {"A", "shared", ""}, {"", "data", "personal"}, {"", "personal", "personal"},
	} {
		t.Run(tc.group+"/"+tc.ref, func(t *testing.T) {
			got, err := resolveArtifact(context.Background(), c, "", tc.ref, tc.group)
			if got.ID != tc.id || (err != nil) != (tc.id == "") {
				t.Fatalf("resolved ID %q, error %v, want ID %q", got.ID, err, tc.id)
			}
		})
	}
}

func TestArtifactSearchAndMetadataCommands(t *testing.T) {
	type call struct{ method, target, body string }
	var calls []call
	transport := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = transport })
	http.DefaultTransport = artifactTestTransport(func(r *http.Request) (*http.Response, error) {
		var body []byte
		if r.Body != nil {
			body, _ = io.ReadAll(r.Body)
		}
		calls = append(calls, call{r.Method, r.URL.RequestURI(), string(body)})
		w := httptest.NewRecorder()
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v1/artifacts":
			_ = json.NewEncoder(w).Encode(api.ArtifactPage{Total: 1, Artifacts: []api.Artifact{{ID: "a-1", Name: "data", Owner: "alice", Owned: true}}})
		case "GET /api/v1/me":
			_ = json.NewEncoder(w).Encode(api.UserInfo{Namespace: "u-alice"})
		default:
			_ = json.NewEncoder(w).Encode(api.Artifact{ID: "a-1", Name: "data", Owner: "alice", Type: "dataset"})
		}
		return w.Result(), nil
	})
	c, err := heph.NewClient("http://fixture.test", nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		args []string
		call call
	}{
		{[]string{"ls"}, call{"GET", "/api/v1/artifacts?limit=50", ""}},
		{[]string{"ls", "--type", "model", "--q", "llama", "--tag", "llm", "--visibility", "public", "--limit", "5", "--offset", "10"},
			call{"GET", "/api/v1/artifacts?limit=5&offset=10&q=llama&tag=llm&type=model&visibility=public", ""}},
		{[]string{"create", "data", "--type", "dataset", "--description", "Fraud samples", "--tags", "NLP,fraud"},
			call{"POST", "/api/v1/artifacts", `{"name":"data","type":"dataset","description":"Fraud samples","tags":["NLP","fraud"]}`}},
		{[]string{"update", "data", "--description", "Fraud samples 2024"},
			call{"PATCH", "/api/v1/artifacts/a-1", `{"description":"Fraud samples 2024","tags":null}`}},
		{[]string{"update", "data", "--tags", ""},
			call{"PATCH", "/api/v1/artifacts/a-1", `{"tags":[]}`}},
	} {
		t.Run(strings.Join(tc.args, " "), func(t *testing.T) {
			calls = nil
			cmd := artifactCommand(func() (*heph.Client, error) { return c, nil })
			cmd.SetArgs(tc.args)
			if err := cmd.Execute(); err != nil {
				t.Fatalf("heph artifact %s: %v", strings.Join(tc.args, " "), err)
			}
			// An update resolves its name through the listing and the caller's namespace
			// before it patches. The listing takes the server's page size.
			listed := len(calls) == 3 && calls[0] == (call{"GET", "/api/v1/artifacts?", ""}) &&
				calls[1] == (call{"GET", "/api/v1/me", ""})
			if tc.args[0] != "update" && len(calls) != 1 || tc.args[0] == "update" && !listed || calls[len(calls)-1] != tc.call {
				t.Fatalf("calls = %+v, want %+v", calls, tc.call)
			}
		})
	}
	// An update with nothing to change stops before it reaches the control plane.
	calls = nil
	cmd := artifactCommand(func() (*heph.Client, error) { return c, nil })
	cmd.SetArgs([]string{"update", "data"})
	if err := cmd.Execute(); err == nil || err.Error() != "pass --description or --tags" || len(calls) != 0 {
		t.Fatalf("empty update: %v, calls %+v", err, calls)
	}
}

func TestArtifactDeleteCommand(t *testing.T) {
	type call struct{ method, target string }
	var calls []call
	transport := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = transport })
	http.DefaultTransport = artifactTestTransport(func(r *http.Request) (*http.Response, error) {
		calls = append(calls, call{r.Method, r.URL.RequestURI()})
		w := httptest.NewRecorder()
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v1/artifacts":
			_ = json.NewEncoder(w).Encode(api.ArtifactPage{Total: 1, Artifacts: []api.Artifact{{ID: "g-1", Name: "weights", Owner: "group/lab", Owned: true}}})
		case "GET /api/v1/me":
			_ = json.NewEncoder(w).Encode(api.UserInfo{Namespace: "u-alice"})
		case "DELETE /api/v1/artifacts/g-1":
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":{"code":"NOT_FOUND","message":"artifact is unavailable"}}`))
		}
		return w.Result(), nil
	})
	c, err := heph.NewClient("http://fixture.test", nil)
	if err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) error {
		calls = nil
		cmd := artifactCommand(func() (*heph.Client, error) { return c, nil })
		cmd.SetArgs(append([]string{"delete"}, args...))
		return cmd.Execute()
	}
	// A group-shared artifact is deleted by name under its group.
	if err := run("weights", "--group", "lab"); err != nil {
		t.Fatalf("delete --group lab weights: %v", err)
	}
	if !slices.Equal(calls, []call{{"GET", "/api/v1/artifacts?group=lab"}, {"DELETE", "/api/v1/artifacts/g-1"}}) {
		t.Fatalf("delete calls = %+v", calls)
	}
	// Without the group the name stays unavailable to the caller and nothing is deleted.
	if err := run("weights"); err == nil || !strings.Contains(err.Error(), `"weights" is unavailable`) {
		t.Fatalf("delete without group = %v", err)
	}
	for _, c := range calls {
		if c.method == "DELETE" {
			t.Fatalf("delete without group reached the control plane: %+v", calls)
		}
	}
}

// A name resolves against every artifact the caller may see, not only the first page.
func TestArtifactResolutionReadsEveryPage(t *testing.T) {
	var requested []string
	transport := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = transport })
	http.DefaultTransport = artifactTestTransport(func(r *http.Request) (*http.Response, error) {
		requested = append(requested, r.URL.RequestURI())
		w := httptest.NewRecorder()
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/artifacts":
			items := []api.Artifact{{ID: "first", Name: "alpha", Owner: "alice"}}
			if r.URL.Query().Get("offset") == "1" {
				items = []api.Artifact{{ID: "second", Name: "training", Owner: "alice"}}
			}
			_ = json.NewEncoder(w).Encode(api.ArtifactPage{Artifacts: items, Total: 2})
		case "/api/v1/me":
			_ = json.NewEncoder(w).Encode(api.UserInfo{Namespace: "u-alice"})
		case "/api/v1/artifacts/outside-id":
			_ = json.NewEncoder(w).Encode(api.Artifact{ID: "outside-id", Name: "elsewhere", Owner: "group/other"})
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":{"code":"NOT_FOUND","message":"artifact or version is unavailable"}}`))
		}
		return w.Result(), nil
	})
	c, err := heph.NewClient("http://fixture.test", nil)
	if err != nil {
		t.Fatal(err)
	}
	a, err := resolveArtifact(context.Background(), c, "", "training", "")
	if err != nil || a.ID != "second" {
		t.Fatalf("resolved %+v, %v", a, err)
	}
	if !slices.Equal(requested, []string{"/api/v1/artifacts?", "/api/v1/artifacts?offset=1", "/api/v1/me"}) {
		t.Fatalf("requests = %q", requested)
	}
	// An ID still names an artifact outside the listing of the group, and an unknown name
	// stays unavailable after that lookup.
	requested = nil
	if a, err = resolveArtifact(context.Background(), c, "", "outside-id", ""); err != nil || a.ID != "outside-id" {
		t.Fatalf("resolved an artifact outside the listing: %+v, %v", a, err)
	}
	if _, err = resolveArtifact(context.Background(), c, "", "missing", ""); err == nil || !strings.Contains(err.Error(), `"missing" is unavailable`) {
		t.Fatalf("resolved a missing artifact: %v", err)
	}
	if !slices.Equal(requested, []string{"/api/v1/artifacts?", "/api/v1/artifacts?offset=1", "/api/v1/me", "/api/v1/artifacts/outside-id",
		"/api/v1/artifacts?", "/api/v1/artifacts?offset=1", "/api/v1/me", "/api/v1/artifacts/missing"}) {
		t.Fatalf("requests = %q", requested)
	}
}

func TestArtifactPreRun(t *testing.T) {
	for _, kind := range []string{"dataset", "invalid"} {
		t.Run(kind, func(t *testing.T) {
			root := newRoot()
			root.SetArgs([]string{"artifact", "ls", "--type", kind})
			cmd, _, err := root.Find([]string{"artifact", "ls"})
			if err != nil {
				t.Fatal(err)
			}
			progressInitialized := false
			initProgress := root.PersistentPreRun
			root.PersistentPreRun = func(cmd *cobra.Command, args []string) {
				initProgress(cmd, args)
				progressInitialized = true
			}
			ran := false
			cmd.RunE = func(*cobra.Command, []string) error {
				ran = true
				if !progressInitialized {
					t.Error("root progress hook did not run before artifact command")
				}
				return nil
			}

			err = root.ExecuteContext(context.Background())
			if kind == "invalid" {
				if err == nil || err.Error() != "--type must be dataset or model" || ran {
					t.Fatalf("invalid type: error = %v, command ran = %v", err, ran)
				}
			} else if err != nil || !ran {
				t.Fatalf("valid type: error = %v, command ran = %v", err, ran)
			}
		})
	}
}

// The save addresses a run by its job UID: the endpoint is the job history, so a save works after
// the Pods of the run are gone. Retrying the command re-sends the request that was made, whose
// derived idempotency key is the same, and the server answers with the version that request stored.
func TestArtifactSaveCommand(t *testing.T) {
	type call struct{ target, body string }
	var calls []call
	transport := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = transport })
	saved := map[string]int{}
	http.DefaultTransport = artifactTestTransport(func(r *http.Request) (*http.Response, error) {
		var body []byte
		if r.Body != nil {
			body, _ = io.ReadAll(r.Body)
		}
		calls = append(calls, call{r.Method + " " + r.URL.RequestURI(), string(body)})
		w := httptest.NewRecorder()
		w.Header().Set("Content-Type", "application/json")
		var req api.SaveJobArtifactRequest
		_ = json.Unmarshal(body, &req)
		if r.Method == "POST" && r.URL.Path == "/api/v1/job-history/5c1f-run/artifact" {
			if saved[req.IdempotencyKey] == 0 {
				saved[req.IdempotencyKey] = len(saved) + 1
			}
			w.WriteHeader(http.StatusAccepted)
			version := saved[req.IdempotencyKey]
			_ = json.NewEncoder(w).Encode(api.ArtifactImport{
				Job: "artifact-import",
				Version: api.ArtifactVersion{ArtifactID: "weights-id", Owner: "alice", Name: "weights", Version: version,
					Import: &api.ArtifactImportState{Status: "importing"}},
			})
			return w.Result(), nil
		}
		t.Errorf("unexpected request %s %s", r.Method, r.URL)
		return w.Result(), nil
	})
	c, err := heph.NewClient("http://fixture.test", nil)
	if err != nil {
		t.Fatal(err)
	}
	// run executes one save and returns the idempotency key it sent.
	run := func(args ...string) (string, error) {
		t.Helper()
		calls = nil
		cmd := artifactCommand(func() (*heph.Client, error) { return c, nil })
		var output bytes.Buffer
		cmd.SetOut(&output)
		cmd.SetArgs(append([]string{"save", "5c1f-run"}, args...))
		err := cmd.Execute()
		if len(calls) > 1 {
			t.Fatalf("requests = %+v, want at most one", calls)
		}
		if len(calls) == 0 {
			return "", err
		}
		if calls[0].target != "POST /api/v1/job-history/5c1f-run/artifact?group=lab" {
			t.Fatalf("request = %s, want the save under the job's group", calls[0].target)
		}
		var req api.SaveJobArtifactRequest
		if err := json.Unmarshal([]byte(calls[0].body), &req); err != nil {
			t.Fatalf("request body %s: %v", calls[0].body, err)
		}
		if err == nil && (!strings.Contains(output.String(), "weights-id") || !strings.Contains(output.String(), "importing")) {
			t.Fatalf("save output = %q", output.String())
		}
		return req.IdempotencyKey, err
	}

	// The first save of a cleaned-up run stores the run directory as version 1.
	if _, err := run("--name", "weights", "--type", "model", "--group", "lab", "--description", "Run 5c1f"); err != nil {
		t.Fatalf("first save: %v", err)
	}
	if calls[0].body != `{"name":"weights","type":"model","description":"Run 5c1f","idempotency_key":"`+derivedKey+`"}` {
		t.Fatalf("first save body = %s", calls[0].body)
	}

	// Retrying the same command reaches the original save.
	key, err := run("--name", "weights", "--type", "model", "--group", "lab", "--description", "Run 5c1f")
	if err != nil || key != derivedKey || len(saved) != 1 {
		t.Fatalf("retry = %q, %v, want the same key %q", key, err, derivedKey)
	}

	// An explicit key replaces the derived one, and a group-owned save is another request.
	if key, err = run("--name", "weights", "--type", "model", "--group", "lab", "--idempotency-key", "second-copy"); err != nil || key != "second-copy" {
		t.Fatalf("explicit key = %q, %v", key, err)
	}
	if key, err = run("--name", "weights", "--type", "model", "--group", "lab", "--group-owned"); err != nil || key == derivedKey {
		t.Fatalf("group-owned key = %q, %v, want another request", key, err)
	}

	// Refusals before any request: a save without a name, a group-owned artifact without its
	// group, and a blank group.
	if _, err := run("--type", "model"); err == nil || !strings.Contains(err.Error(), `"name"`) || len(calls) != 0 {
		t.Fatalf("missing name = %v, calls %+v", err, calls)
	}
	if _, err := run("--name", "w", "--group-owned"); err == nil || err.Error() != "--group-owned requires --group" || len(calls) != 0 {
		t.Fatalf("group-owned without group = %v, calls %+v", err, calls)
	}
	if _, err := run("--name", "w", "--group", " \t "); err == nil || err.Error() != "--group must not be empty or whitespace" || len(calls) != 0 {
		t.Fatalf("blank group = %v, calls %+v", err, calls)
	}
}

// derivedKey is what the save above derives: a hex digest that fits the server's idempotency key
// rule without the user ever seeing it.
var derivedKey = saveJobKey("5c1f-run", "lab", api.SaveJobArtifactRequest{CreateArtifactRequest: api.CreateArtifactRequest{Name: "weights", Type: "model"}})
