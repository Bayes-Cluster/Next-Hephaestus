package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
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
			_ = json.NewEncoder(w).Encode([]api.Artifact{
				{ID: "personal", Name: "data", Owner: "alice", Owned: true},
				{ID: "a", Name: "training", Owner: "group/A", Owned: true},
				{ID: "b", Name: "data", Owner: "group/B", Owned: true},
				{ID: "peer", Name: "shared", Owner: "group/A"},
			})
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
