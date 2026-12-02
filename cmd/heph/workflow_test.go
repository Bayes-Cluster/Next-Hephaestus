package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/auth"
	heph "github.com/Bayes-Cluster/Next-Hephaestus/internal/client"
	"golang.org/x/oauth2"
)

func TestCLIHeadlessRejectsHTTP(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("local HTTP server received a request")
		_, _ = w.Write([]byte("{}"))
	}))
	defer server.Close()
	tlsServer := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer api-fixture" || r.Header.Get("X-Heph-Git-Token") != "" {
			t.Error("unexpected HTTPS identity request credentials")
		}
		_, _ = w.Write([]byte("{}"))
	}))
	defer tlsServer.Close()
	transport := http.DefaultTransport
	http.DefaultTransport = tlsServer.Client().Transport
	t.Cleanup(func() { http.DefaultTransport = transport })
	t.Setenv("HEPH_TOKEN", "api-fixture")
	t.Setenv("HEPH_GIT_TOKEN", "git-fixture")
	t.Setenv("HEPH_SERVER", server.URL)
	cmd := newRoot()
	cmd.SetArgs([]string{"whoami", "--json"})
	if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "HTTPS") {
		t.Fatalf("expected HTTPS requirement, got %v", err)
	}
	cmd = newRoot()
	cmd.SetOut(&bytes.Buffer{})
	cmd.SetArgs([]string{"--server", tlsServer.URL, "whoami", "--json"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
}

func TestCLIRepositoryCredential(t *testing.T) {
	dir := t.TempDir()
	for _, args := range [][]string{
		{"init", "-q"},
		{"remote", "add", "origin", "git@git.example.test:team/repo.git"},
		{"-c", "user.name=Test", "-c", "user.email=test@example.test", "-c", "commit.gpgsign=false", "commit", "--allow-empty", "-qm", "fixture"},
	} {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("prepare repository: %v: %s", err, out)
		}
	}
	manifest := filepath.Join(dir, "workflow.yaml")
	if err := os.WriteFile(manifest, []byte("kind: Workflow\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("GIT_CONFIG_COUNT", "3")
	t.Setenv("GIT_CONFIG_KEY_0", "credential.helper")
	t.Setenv("GIT_CONFIG_VALUE_0", "")
	t.Setenv("GIT_CONFIG_KEY_1", "credential.useHttpPath")
	t.Setenv("GIT_CONFIG_VALUE_1", "true")
	t.Setenv("GIT_CONFIG_KEY_2", "credential.helper")
	for _, tc := range []struct {
		name, endpoint string
		args           []string
	}{
		{"job", "/api/v1/jobs", []string{"run", "--working-dir", dir, "--", "true"}},
		{"workflow", "/api/v1/workflows", []string{"workflow", "submit", "--working-dir", dir, "--manifest", manifest}},
	} {
		for _, mode := range []string{"helper", "fallback", "environment"} {
			t.Run(tc.name+"/"+mode, func(t *testing.T) {
				t.Setenv("XDG_CONFIG_HOME", t.TempDir())
				t.Setenv("HEPH_TOKEN", "")
				t.Setenv("HEPH_GIT_TOKEN", "")
				helper, username, token, bearer := "", "", "login-fixture", "id-fixture"
				if mode != "fallback" {
					helper = `!f() { input=$(cat); case "$input" in *host=git.example.test*path=team/repo.git*) printf 'username=cnb\npassword=helper-fixture\n';; esac; }; f`
					username, token = "cnb", "helper-fixture"
				}
				if mode == "environment" {
					username, token, bearer = "", "git-env-fixture", "id-env-fixture"
					t.Setenv("HEPH_TOKEN", bearer)
					t.Setenv("HEPH_GIT_TOKEN", token)
				}
				t.Setenv("GIT_CONFIG_VALUE_2", helper)
				h := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Path != tc.endpoint || r.Header.Get("Authorization") != "Bearer "+bearer || r.Header.Get("X-Heph-Git-Token") != token || r.Header.Get("X-Heph-Git-Username") != username {
						t.Error("unexpected submission endpoint or credential headers")
					}
					_, _ = w.Write([]byte(`{"name":"demo"}`))
				}))
				defer h.Close()
				defaultTransport := http.DefaultTransport
				http.DefaultTransport = h.Client().Transport
				t.Cleanup(func() { http.DefaultTransport = defaultTransport })
				path, err := auth.CredentialsPath()
				if err != nil {
					t.Fatal(err)
				}
				creds := auth.Credentials{Server: h.URL, Issuer: h.URL, ClientID: "fixture", IDToken: "id-fixture", IDExpiry: time.Now().Add(time.Hour), Token: &oauth2.Token{AccessToken: "login-fixture"}}
				if mode != "environment" {
					if err := creds.Save(path); err != nil {
						t.Fatal(err)
					}
				}
				cmd := newRoot()
				var out, stderr bytes.Buffer
				cmd.SetOut(&out)
				cmd.SetErr(&stderr)
				t.Setenv("HEPH_SERVER", h.URL)
				cmd.SetArgs(append([]string{"--json"}, tc.args...))
				if err := cmd.Execute(); err != nil {
					t.Fatal(err)
				}
				if strings.Contains(stderr.String(), heph.MissingLocalGitCredential) != (mode == "fallback") ||
					strings.Contains(out.String()+stderr.String(), token) {
					t.Fatal("unexpected credential diagnostic")
				}
			})
		}
	}
}

func TestWorkflowLifecycleCommands(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v1/workflows":
			_, _ = w.Write([]byte(`[{"name":"pipe","status":"Running"}]`))
		case "POST /api/v1/workflows/pipe/terminate":
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	client, err := heph.NewClient(server.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"ps"}, "Running"},
		{[]string{"ls"}, "Running"},
		{[]string{"cancel", "pipe"}, "Termination requested for pipe."},
	} {
		t.Run(tc.args[0], func(t *testing.T) {
			cmd := workflowCommand(func() (*heph.Client, error) { return client, nil })
			var out bytes.Buffer
			cmd.SetOut(&out)
			cmd.SetArgs(tc.args)
			if err := cmd.Execute(); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(out.String(), tc.want) {
				t.Errorf("output = %q, want %q", out.String(), tc.want)
			}
		})
	}
}
