package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// doctorFixture runs heph doctor against a fixture server: it swaps the default transport
// for the test one, isolates configuration, and authenticates with a fixture token. The
// caller chooses the working directory with t.Chdir first. A run carrying --json has its
// report decoded; text output is returned unparsed.
func doctorFixture(t *testing.T, handler http.HandlerFunc, args ...string) (doctorReport, string, error) {
	t.Helper()
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	server := httptest.NewTLSServer(handler)
	t.Cleanup(server.Close)
	transport := http.DefaultTransport
	http.DefaultTransport = server.Client().Transport
	t.Cleanup(func() { http.DefaultTransport = transport })
	t.Setenv("HEPH_SERVER", server.URL)
	t.Setenv("HEPH_TOKEN", "fixture")
	out, err := runCLI(t, args...)
	if strings.Contains(out, "fixture") {
		t.Errorf("doctor output leaked the fixture token: %s", out)
	}
	var report doctorReport
	if slices.Contains(args, "--json") {
		decoder := json.NewDecoder(strings.NewReader(out))
		if decodeErr := decoder.Decode(&report); decodeErr != nil {
			t.Fatalf("doctor output does not start with a JSON report: %v\n%s", decodeErr, out)
		}
	}
	return report, out, err
}

// doctorRoutes serves every route doctor reads, with the tenant, group and billing states
// the test picks.
func doctorRoutes(t *testing.T, tenantStatus, groupStatus, billingState string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/healthz":
			fmt.Fprint(w, `{"status":"ok"}`)
		case "/api/v1/me":
			fmt.Fprintf(w, `{"username":"alice","role":"member","status":%q}`, tenantStatus)
		case "/api/v1/groups":
			fmt.Fprintf(w, `[{"id":"alpha","display_name":"Alpha","role":"member","default":true,"status":%q},
				{"id":"beta","display_name":"Beta","role":"member","default":false,"status":"active"}]`, groupStatus)
		case "/api/v1/billing/summary":
			group := r.URL.Query().Get("group")
			if group == "" {
				group = "alpha"
			}
			fmt.Fprintf(w, `{"group_id":%q,"billing_state":%q,"balance_micros":12345678,"currency":"USD","month_spend_micros":1000000}`, group, billingState)
		case "/api/v1/quota":
			// Quota sits behind accessActive on the server: only an active tenant reads it.
			if tenantStatus != "active" {
				code := "TENANT_SUSPENDED"
				if tenantStatus == "pending_approval" {
					code = "TENANT_PENDING_APPROVAL"
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusForbidden)
				fmt.Fprintf(w, `{"error":{"code":%q,"message":"tenant approval required"}}`, code)
				return
			}
			fmt.Fprintf(w, `{"cluster_queue":{"name":"alpha-queue"}}`)
		default:
			t.Errorf("unexpected request %s", r.URL)
			http.NotFound(w, r)
		}
	}
}

func doctorCheckNamed(t *testing.T, report doctorReport, name string) doctorCheck {
	t.Helper()
	for _, check := range report.Checks {
		if check.Name == name {
			return check
		}
	}
	t.Fatalf("no %q check among %+v", name, report.Checks)
	return doctorCheck{}
}

// doctorRepo prepares the working directory as a Git checkout with the origin remote and
// credential helper a test asks for, under an isolated HOME with no ambient Git config, so
// a machine-level credential helper cannot flip the expectations.
func doctorRepo(t *testing.T, origin, helper string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	empty := filepath.Join(home, "empty-gitconfig")
	if err := os.WriteFile(empty, nil, 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", empty)
	t.Setenv("GIT_CONFIG_SYSTEM", empty)
	git := func(args ...string) {
		cmd := exec.Command("git", args...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %s (%v)", args, out, err)
		}
	}
	git("init", "-q")
	if origin != "" {
		git("remote", "add", "origin", origin)
	}
	if helper != "" {
		git("config", "credential.helper", helper)
	}
}

func TestDoctorAllClear(t *testing.T) {
	t.Chdir(t.TempDir())
	report, out, err := doctorFixture(t, doctorRoutes(t, "active", "active", "active"), "doctor", "--json")
	if err != nil {
		t.Fatalf("doctor: %v\n%s", err, out)
	}
	if !report.OK || len(report.Checks) != 5 {
		t.Fatalf("report = %+v", report)
	}
	for i, name := range []string{"health", "auth", "group", "quota", "git"} {
		if report.Checks[i].Name != name {
			t.Errorf("check %d = %s, want %s", i, report.Checks[i].Name, name)
		}
	}
	if auth := doctorCheckNamed(t, report, "auth"); auth.Status != doctorOK || !strings.Contains(auth.Detail, "alice") || !strings.Contains(auth.Detail, "PAT via HEPH_TOKEN") {
		t.Errorf("auth = %+v", auth)
	}
	if group := doctorCheckNamed(t, report, "group"); group.Status != doctorOK || !strings.Contains(group.Detail, `"alpha"`) || !strings.Contains(group.Detail, "default") {
		t.Errorf("group = %+v", group)
	}
	if quota := doctorCheckNamed(t, report, "quota"); quota.Status != doctorOK || !strings.Contains(quota.Detail, "$12.35") {
		t.Errorf("quota = %+v", quota)
	}
	if git := doctorCheckNamed(t, report, "git"); git.Status != doctorSkip {
		t.Errorf("git = %+v", git)
	}
}

func TestDoctorSuspended(t *testing.T) {
	t.Chdir(t.TempDir())
	report, _, err := doctorFixture(t, doctorRoutes(t, "suspended", "active", "active"), "doctor", "--json")
	if code := exitCodeOfErr(t, err); code != 1 {
		t.Fatalf("exit code = %d, want 1", code)
	}
	if report.OK {
		t.Fatalf("report = %+v", report)
	}
	if auth := doctorCheckNamed(t, report, "auth"); auth.Status != doctorFail || !strings.Contains(auth.Detail, "suspended") || !strings.Contains(auth.Detail, "TENANT_SUSPENDED") || !strings.Contains(auth.Detail, "PAT via HEPH_TOKEN") {
		t.Errorf("auth = %+v", auth)
	}
	if group := doctorCheckNamed(t, report, "group"); group.Status != doctorSkip {
		t.Errorf("group = %+v", group)
	}
	if git := doctorCheckNamed(t, report, "git"); git.Status != doctorSkip {
		t.Errorf("git = %+v", git)
	}
}

func TestDoctorPendingKeepsChecking(t *testing.T) {
	t.Chdir(t.TempDir())
	report, _, err := doctorFixture(t, doctorRoutes(t, "pending_approval", "active", "active"), "doctor", "--json")
	if err != nil {
		t.Fatalf("a pending tenant must not fail the command: %v", err)
	}
	if !report.OK {
		t.Fatalf("report = %+v", report)
	}
	if auth := doctorCheckNamed(t, report, "auth"); auth.Status != doctorWarn || !strings.Contains(auth.Detail, "pending approval") || !strings.Contains(auth.Detail, "PAT via HEPH_TOKEN") {
		t.Errorf("auth = %+v", auth)
	}
	// Quota sits behind accessActive, so the check is skipped, not failed, while pending.
	if quota := doctorCheckNamed(t, report, "quota"); quota.Status != doctorSkip || !strings.Contains(quota.Detail, "TENANT_PENDING_APPROVAL") {
		t.Errorf("quota = %+v", quota)
	}
	if group := doctorCheckNamed(t, report, "group"); group.Status != doctorOK {
		t.Errorf("group = %+v", group)
	}
}

func TestDoctorArchivedGroup(t *testing.T) {
	t.Chdir(t.TempDir())
	report, _, err := doctorFixture(t, doctorRoutes(t, "active", "archived", "active"), "doctor", "--json")
	if code := exitCodeOfErr(t, err); code != 1 {
		t.Fatalf("exit code = %d, want 1", code)
	}
	if group := doctorCheckNamed(t, report, "group"); group.Status != doctorFail || !strings.Contains(group.Detail, "archived") {
		t.Errorf("group = %+v", group)
	}
	if quota := doctorCheckNamed(t, report, "quota"); quota.Status != doctorSkip {
		t.Errorf("quota = %+v", quota)
	}
}

func TestDoctorBillingStates(t *testing.T) {
	for _, tc := range []struct {
		state, status string
		fail          bool
	}{
		{state: "suspended", status: doctorFail, fail: true},
		{state: "warning", status: doctorWarn},
	} {
		t.Run(tc.state, func(t *testing.T) {
			t.Chdir(t.TempDir())
			report, _, err := doctorFixture(t, doctorRoutes(t, "active", "active", tc.state), "doctor", "--json")
			if tc.fail {
				if code := exitCodeOfErr(t, err); code != 1 {
					t.Fatalf("exit code = %d, want 1", code)
				}
			} else {
				if err != nil {
					t.Fatalf("warnings must not fail the command: %v", err)
				}
				if !report.OK {
					t.Errorf("a warning-only run must stay ok: %+v", report)
				}
			}
			if quota := doctorCheckNamed(t, report, "quota"); quota.Status != tc.status || !strings.Contains(quota.Detail, tc.state) {
				t.Errorf("quota = %+v", quota)
			}
		})
	}
}

// A quota read failure must not hide the billing state: the state leads the detail and the
// check still fails.
func TestDoctorQuotaErrorKeepsBillingState(t *testing.T) {
	for _, state := range []string{"suspended", "warning"} {
		t.Run(state, func(t *testing.T) {
			t.Chdir(t.TempDir())
			handler := doctorRoutes(t, "active", "active", state)
			report, _, err := doctorFixture(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/v1/quota" {
					http.Error(w, "down", http.StatusServiceUnavailable)
					return
				}
				handler(w, r)
			}, "doctor", "--json")
			if code := exitCodeOfErr(t, err); code != 1 {
				t.Fatalf("exit code = %d, want 1", code)
			}
			quota := doctorCheckNamed(t, report, "quota")
			if quota.Status != doctorFail || !strings.Contains(quota.Detail, state) || !strings.Contains(quota.Detail, "quota read failed") {
				t.Errorf("quota = %+v", quota)
			}
		})
	}
}

func TestDoctorGroupFlag(t *testing.T) {
	t.Chdir(t.TempDir())
	var queried string
	handler := doctorRoutes(t, "active", "active", "active")
	report, _, err := doctorFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/billing/summary" {
			queried = r.URL.Query().Get("group")
		}
		handler(w, r)
	}, "doctor", "--json", "--group", "beta")
	if err != nil {
		t.Fatal(err)
	}
	if queried != "beta" {
		t.Errorf("billing queried group %q", queried)
	}
	if group := doctorCheckNamed(t, report, "group"); group.Status != doctorOK || !strings.Contains(group.Detail, `"beta"`) || strings.Contains(group.Detail, "default") {
		t.Errorf("group = %+v", group)
	}
}

func TestDoctorNoLogin(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Chdir(t.TempDir())
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/healthz" {
			t.Errorf("unexpected request %s", r.URL)
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"status":"ok"}`)
	}))
	t.Cleanup(server.Close)
	transport := http.DefaultTransport
	http.DefaultTransport = server.Client().Transport
	t.Cleanup(func() { http.DefaultTransport = transport })
	t.Setenv("HEPH_SERVER", server.URL)
	t.Setenv("HEPH_TOKEN", "")
	out, err := runCLI(t, "doctor", "--json")
	decoder := json.NewDecoder(strings.NewReader(out))
	var report doctorReport
	if decodeErr := decoder.Decode(&report); decodeErr != nil {
		t.Fatalf("doctor output does not start with a JSON report: %v\n%s", decodeErr, out)
	}
	if code := exitCodeOfErr(t, err); code != 1 {
		t.Fatalf("exit code = %d, want 1", code)
	}
	if health := doctorCheckNamed(t, report, "health"); health.Status != doctorOK {
		t.Errorf("health = %+v", health)
	}
	if auth := doctorCheckNamed(t, report, "auth"); auth.Status != doctorFail || !strings.Contains(auth.Detail, "run heph login first") {
		t.Errorf("auth = %+v", auth)
	}
}

func TestDoctorText(t *testing.T) {
	t.Chdir(t.TempDir())
	_, out, err := doctorFixture(t, doctorRoutes(t, "active", "active", "active"), "doctor")
	if err != nil {
		t.Fatalf("doctor: %v\n%s", err, out)
	}
	for _, want := range []string{"health", "server answered /healthz", "PAT via HEPH_TOKEN", `group "alpha"`, "balance $12.35", "no usable checkout here"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in %q", want, out)
		}
	}
}

func TestDoctorGitCredential(t *testing.T) {
	const helper = "!f() { echo username=alice; echo password=secret; }; f"
	t.Run("helper answers", func(t *testing.T) {
		t.Chdir(t.TempDir())
		doctorRepo(t, "https://git.example.com/org/repo.git", helper)
		report, out, err := doctorFixture(t, doctorRoutes(t, "active", "active", "active"), "doctor", "--json")
		if err != nil {
			t.Fatalf("doctor: %v\n%s", err, out)
		}
		git := doctorCheckNamed(t, report, "git")
		if git.Status != doctorOK || !strings.Contains(git.Detail, "git.example.com/org/repo.git") || !strings.Contains(git.Detail, "user alice") {
			t.Fatalf("git = %+v", git)
		}
		if strings.Contains(out, "secret") {
			t.Fatalf("report leaked the credential secret: %s", out)
		}
	})
	t.Run("no helper", func(t *testing.T) {
		t.Chdir(t.TempDir())
		doctorRepo(t, "https://git.example.com/org/repo.git", "")
		report, out, err := doctorFixture(t, doctorRoutes(t, "active", "active", "active"), "doctor", "--json")
		if err != nil {
			t.Fatalf("a missing credential only warns: %v\n%s", err, out)
		}
		if git := doctorCheckNamed(t, report, "git"); git.Status != doctorWarn || !strings.Contains(git.Detail, "login token") {
			t.Errorf("git = %+v", git)
		}
	})
	t.Run("git token covers submissions", func(t *testing.T) {
		t.Chdir(t.TempDir())
		doctorRepo(t, "https://git.example.com/org/repo.git", "")
		t.Setenv("HEPH_GIT_TOKEN", "git-session-secret")
		report, out, err := doctorFixture(t, doctorRoutes(t, "active", "active", "active"), "doctor", "--json")
		if err != nil {
			t.Fatalf("a missing credential is fine with HEPH_GIT_TOKEN: %v\n%s", err, out)
		}
		if git := doctorCheckNamed(t, report, "git"); git.Status != doctorOK || !strings.Contains(git.Detail, "HEPH_GIT_TOKEN") {
			t.Errorf("git = %+v", git)
		}
		if strings.Contains(out, "git-session-secret") {
			t.Errorf("report leaked HEPH_GIT_TOKEN: %s", out)
		}
	})
	t.Run("git missing", func(t *testing.T) {
		t.Chdir(t.TempDir())
		t.Setenv("PATH", t.TempDir())
		report, _, err := doctorFixture(t, doctorRoutes(t, "active", "active", "active"), "doctor", "--json")
		if code := exitCodeOfErr(t, err); code != 1 {
			t.Fatalf("exit code = %d, want 1", code)
		}
		if git := doctorCheckNamed(t, report, "git"); git.Status != doctorFail || !strings.Contains(git.Detail, "git not found") {
			t.Errorf("git = %+v", git)
		}
	})
}

// exitCodeOfErr reports the status the CLI would exit with, tolerating a nil error.
func exitCodeOfErr(t *testing.T, err error) int {
	t.Helper()
	if err == nil {
		return 0
	}
	return exitCodeOf(err)
}
