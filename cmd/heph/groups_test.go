package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	heph "github.com/Bayes-Cluster/Next-Hephaestus/internal/client"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	"github.com/spf13/cobra"
)

// TestMain keeps the commands under test away from the developer's own heph config.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "heph-config-")
	if err != nil {
		panic(err)
	}
	os.Setenv("XDG_CONFIG_HOME", dir)
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

// setLocalDefaults writes the user config that `heph config` manages.
func setLocalDefaults(t *testing.T, contents string) {
	t.Helper()
	config, err := configPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(config), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config, []byte(contents), 0600); err != nil {
		t.Fatal(err)
	}
}

// runJSON executes heph with --json and fails the test on an error.
func runJSON(t *testing.T, args ...string) {
	t.Helper()
	if _, err := runCLI(t, slices.Concat([]string{"--json"}, args)...); err != nil {
		t.Fatalf("heph %s: %v", strings.Join(args, " "), err)
	}
}

type submission struct{ path, group string }

// captureSubmissions fakes the control plane behind every submission endpoint and reports the
// group each submission's body names. Tokens come from the environment, so no login is needed.
func captureSubmissions(t *testing.T) <-chan submission {
	t.Helper()
	seen := make(chan submission, 32)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
			http.NotFound(w, r)
			return
		}
		var body struct{ Group string }
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		seen <- submission{r.URL.Path, body.Group}
		_, _ = w.Write([]byte(`{"name":"demo"}`))
	}))
	t.Cleanup(server.Close)
	transport := http.DefaultTransport
	http.DefaultTransport = server.Client().Transport
	t.Cleanup(func() { http.DefaultTransport = transport })
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("HEPH_TOKEN", "id-fixture")
	t.Setenv("HEPH_GIT_TOKEN", "git-fixture")
	t.Setenv("HEPH_SERVER", server.URL)
	return seen
}

func submitted(t *testing.T, seen <-chan submission) submission {
	t.Helper()
	select {
	case got := <-seen:
		return got
	case <-time.After(5 * time.Second):
		t.Fatal("no submission reached the control plane")
		return submission{}
	}
}

func TestGroupCommands(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	setLocalDefaults(t, "default_group: research\n")
	requests := make(chan string, 16)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests <- r.Method + " " + r.URL.RequestURI()
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v1/groups":
			_, _ = w.Write([]byte(`[{"id":"lab","role":"member","default":true},{"id":"research","role":"admin","default":false}]`))
		case "PUT /api/v1/groups/research/default":
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	run := func(args ...string) string {
		t.Helper()
		var out bytes.Buffer
		cmd := &cobra.Command{Use: "heph"}
		cmd.PersistentFlags().Bool("json", false, "")
		cmd.AddCommand(groupsCommand(func() (*heph.Client, error) { return heph.NewClient(server.URL, nil) }))
		cmd.SetOut(&out)
		cmd.SetArgs(append([]string{"group"}, args...))
		if err := cmd.Execute(); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}

	listed := run("ls")
	for _, want := range []string{"Name", "Role", "Default", "lab", "member", "default", "research", "admin",
		"Commands on this machine use research, the local default."} {
		if !strings.Contains(listed, want) || strings.ContainsAny(listed, "\x1b") {
			t.Errorf("group ls output %q does not contain %q", listed, want)
		}
	}
	if out := run("ls", "--json"); !strings.Contains(out, `"default": true`) || strings.Contains(out, "local default") {
		t.Errorf("group ls --json output = %q", out)
	}
	// Without a local default nothing overrides the default group selected on the server.
	setLocalDefaults(t, "")
	if out := run("ls"); strings.Contains(out, "local default") {
		t.Errorf("group ls output = %q reports a local default that is not set", out)
	}

	if out := run("use", "research"); out != "Default group set to research.\n" {
		t.Errorf("group use output = %q", out)
	}
	if out := run("use", "research", "--json"); out != "{\n  \"group\": \"research\",\n  \"status\": \"default\"\n}\n" {
		t.Errorf("group use --json output = %q", out)
	}
	close(requests)
	var sent []string
	for request := range requests {
		sent = append(sent, request)
	}
	if want := []string{"GET /api/v1/groups", "GET /api/v1/groups", "GET /api/v1/groups",
		"PUT /api/v1/groups/research/default", "PUT /api/v1/groups/research/default"}; strings.Join(sent, ",") != strings.Join(want, ",") {
		t.Errorf("requests = %q, want %q", sent, want)
	}
}

// TestGroupMemberResolvesThroughTheRoster pins finding 5: member set and rm resolve the
// username against the group's roster, which carries suspended and pending members too, so a
// suspended member can still be demoted or removed from the CLI.
func TestGroupMemberResolvesThroughTheRoster(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	var sent []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sent = append(sent, r.Method+" "+r.URL.RequestURI())
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v1/groups/lab":
			_, _ = w.Write([]byte(`{"id":"lab","display_name":"Lab","members":[{"tenant_id":"t-riley","username":"riley","role":"admin"},` +
				`{"tenant_id":"t-bob","username":"bob","role":"member"}]}`))
		case "PUT /api/v1/groups/lab/members/t-bob", "DELETE /api/v1/groups/lab/members/t-bob":
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	cmd := &cobra.Command{Use: "heph"}
	cmd.PersistentFlags().Bool("json", false, "")
	cmd.AddCommand(groupsCommand(func() (*heph.Client, error) { return heph.NewClient(server.URL, nil) }))
	cmd.SetArgs([]string{"group", "member", "rm", "lab", "bob"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	setOut := runMemberCommand(t, server.URL, "set", "lab", "bob", "--role", "member")
	if setOut == "" {
		t.Error("member set produced no output")
	}
	for _, want := range []string{
		"DELETE /api/v1/groups/lab/members/t-bob",
		"PUT /api/v1/groups/lab/members/t-bob",
	} {
		if !slices.Contains(sent, want) {
			t.Errorf("requests = %q, missing %q", sent, want)
		}
	}
}

// runMemberCommand runs one member subcommand against its own server.
func runMemberCommand(t *testing.T, url string, args ...string) string {
	t.Helper()
	var out bytes.Buffer
	cmd := &cobra.Command{Use: "heph"}
	cmd.PersistentFlags().Bool("json", false, "")
	cmd.AddCommand(groupsCommand(func() (*heph.Client, error) { return heph.NewClient(url, nil) }))
	cmd.SetOut(&out)
	cmd.SetArgs(append([]string{"group", "member"}, args...))
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

func TestRunSelectsTheGroup(t *testing.T) {
	t.Chdir(t.TempDir())
	for _, args := range [][]string{
		{"init", "-q"},
		{"remote", "add", "origin", "https://git.example.test/team/repo.git"},
		{"-c", "user.name=Test", "-c", "user.email=test@example.test", "-c", "commit.gpgsign=false", "commit", "--allow-empty", "-qm", "fixture"},
	} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("prepare repository: %v: %s", err, out)
		}
	}
	if err := os.WriteFile("heph.yaml", []byte("profiles:\n  train:\n    group: profile-group\n"), 0600); err != nil {
		t.Fatal(err)
	}
	seen := captureSubmissions(t)
	// A submission charges the first group that is named: the flag, the launch profile, the local
	// default. None leaves the choice to the default group selected on the server.
	for _, tc := range []struct {
		name, config, want string
		args               []string
	}{
		{name: "server default", want: ""},
		{name: "local default", config: "default_group: lab\n", want: "lab"},
		{name: "profile over local default", config: "default_group: lab\n", args: []string{"--profile", "train"}, want: "profile-group"},
		{name: "flag over profile", config: "default_group: lab\n", args: []string{"--profile", "train", "--group", "flag-group"}, want: "flag-group"},
		{name: "empty flag returns to the server default", config: "default_group: lab\n", args: []string{"--group", ""}, want: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setLocalDefaults(t, tc.config)
			runJSON(t, slices.Concat([]string{"run", "--flavor", "cpu", "--image", "python"}, tc.args, []string{"--", "true"})...)
			if got := submitted(t, seen); got != (submission{"/api/v1/jobs", tc.want}) {
				t.Fatalf("submission = %+v, want group %q", got, tc.want)
			}
		})
	}
}

func TestDevPodAndWorkflowSelectTheGroup(t *testing.T) {
	dir := t.TempDir()
	write := func(name, contents string) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(contents), 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	profile := write("heph.yaml", "profiles:\n  notebook:\n    group: profile-group\n")
	spec := write("spec.json", `{"steps":[{"name":"check","command":["true"]}]}`)
	groupSpec := write("group-spec.json", `{"group":"spec-group","steps":[{"name":"check","command":["true"]}]}`)
	seen := captureSubmissions(t)
	setLocalDefaults(t, "default_group: lab\n")
	for _, tc := range []struct {
		name string
		args []string
		want submission
	}{
		{"dev create flag", []string{"dev", "create", "studio", "--flavor", "cpu", "--image", "python", "--group", "flag-group"},
			submission{"/api/v1/devpods", "flag-group"}},
		{"dev create profile over local default", []string{"dev", "create", "studio", "--flavor", "cpu", "--image", "python", "--profile", "notebook", "--profile-file", profile},
			submission{"/api/v1/devpods", "profile-group"}},
		{"dev create local default", []string{"dev", "create", "studio", "--flavor", "cpu", "--image", "python"},
			submission{"/api/v1/devpods", "lab"}},
		{"workflow flag over spec", []string{"workflow", "submit", "--spec", groupSpec, "--group", "flag-group"},
			submission{"/api/v1/workflows", "flag-group"}},
		{"workflow spec over local default", []string{"workflow", "submit", "--spec", groupSpec},
			submission{"/api/v1/workflows", "spec-group"}},
		{"workflow local default", []string{"workflow", "submit", "--spec", spec},
			submission{"/api/v1/workflows", "lab"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runJSON(t, tc.args...)
			if got := submitted(t, seen); got != tc.want {
				t.Fatalf("submission = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestReadsSelectTheGroup(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	queries := make(chan string, 16)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		queries <- r.URL.Path + "?" + r.URL.RawQuery
		_, _ = w.Write([]byte(`{}`))
	}))
	defer server.Close()
	client := func() (*heph.Client, error) { return heph.NewClient(server.URL, nil) }
	newRoot := func() *cobra.Command {
		root := &cobra.Command{Use: "heph"}
		root.PersistentFlags().Bool("json", false, "")
		root.AddCommand(
			groupCommand(client, "quota", "", func(c *heph.Client, ctx context.Context, group string) (api.QuotaResponse, error) {
				return c.Quota(ctx, group)
			}),
			billingCommand(client), artifactCommand(client))
		return root
	}
	// A read acts under the first group that is named: the flag, then the local default. None
	// leaves the choice to the default group selected on the server.
	for _, tc := range []struct {
		name, config, want string
		args               []string
	}{
		{name: "server default", args: []string{"quota"}, want: "/api/v1/quota?"},
		{name: "local default", config: "default_group: lab\n", args: []string{"quota"}, want: "/api/v1/quota?group=lab"},
		{name: "flag", config: "default_group: lab\n", args: []string{"quota", "--group", "research"}, want: "/api/v1/quota?group=research"},
		{name: "empty flag returns to the server default", config: "default_group: lab\n", args: []string{"quota", "--group", ""}, want: "/api/v1/quota?"},
		{name: "billing", config: "default_group: lab\n", args: []string{"billing"}, want: "/api/v1/billing/summary?group=lab"},
		{name: "billing ledger", config: "default_group: lab\n", args: []string{"billing", "ledger"}, want: "/api/v1/billing/ledger?group=lab&limit=50&offset=0"},
		{name: "artifacts", args: []string{"artifact", "ls", "--group", "research"}, want: "/api/v1/artifacts?group=research&limit=50"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setLocalDefaults(t, tc.config)
			var out bytes.Buffer
			root := newRoot()
			root.SetOut(&out)
			root.SetArgs(tc.args)
			if err := root.Execute(); err != nil {
				t.Fatalf("heph %s: %v", strings.Join(tc.args, " "), err)
			}
			select {
			case got := <-queries:
				if got != tc.want {
					t.Fatalf("request = %q, want %q", got, tc.want)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("no read reached the control plane")
			}
		})
	}
}
