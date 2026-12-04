package main

import (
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
	for _, args := range [][]string{{"publish", "data"}, {"create", "data", "--new-version"}} {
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
