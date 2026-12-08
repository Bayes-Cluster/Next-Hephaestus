package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
)

// TestJobWaitCLIProcess runs the production entry point with the fixture's TLS root.
func TestJobWaitCLIProcess(t *testing.T) {
	cert := os.Getenv("HEPH_TEST_JOB_WAIT_CERT")
	if cert == "" {
		return
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM([]byte(cert)) {
		t.Fatal("invalid job wait fixture certificate")
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSClientConfig = &tls.Config{RootCAs: roots}
	http.DefaultTransport = transport
	args := slices.Index(os.Args, "--")
	if args < 0 {
		t.Fatal("missing job wait fixture command")
	}
	os.Args = append([]string{"heph"}, os.Args[args+1:]...)
	main()
	os.Exit(0)
}

// heph run --wait reports like heph wait: a timeout prints the latest state and exits 124,
// with the wait pinned to the submitted run's UID.
func TestRunWaitTimeoutPrintsStateAndExits124(t *testing.T) {
	dir := t.TempDir()
	for _, args := range [][]string{
		{"init", "-q"},
		{"remote", "add", "origin", "https://git.example.test/team/repo.git"},
		{"-c", "user.name=Test", "-c", "user.email=test@example.test", "-c", "commit.gpgsign=false", "commit", "--allow-empty", "-qm", "fixture"},
	} {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("prepare repository: %v: %s", err, out)
		}
	}
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("HEPH_TOKEN", "id-fixture")
	t.Setenv("HEPH_GIT_TOKEN", "git-fixture")
	requests := make(chan string, 8)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests <- r.Method + " " + r.URL.RequestURI()
		switch r.Method + " " + r.URL.Path {
		case "POST /api/v1/jobs":
			_, _ = w.Write([]byte(`{"name":"demo","uid":"u1","status":"Queued","pods":[]}`))
		case "GET /api/v1/jobs/demo/wait":
			_, _ = w.Write([]byte(`{"name":"demo","uid":"u1","status":"Running","created_at":"2026-12-03T00:00:00Z","pods":[]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	transport := http.DefaultTransport
	http.DefaultTransport = server.Client().Transport
	t.Cleanup(func() { http.DefaultTransport = transport })
	t.Setenv("HEPH_SERVER", server.URL)

	output, err := runCLI(t, "--json", "run", "--working-dir", dir, "--image", "python", "--wait", "--wait-timeout=200ms", "--", "true")
	var typed *exitError
	if !errors.As(err, &typed) || typed.code != waitTimedOut {
		t.Fatalf("run --wait timeout = %v, want exit %d", err, waitTimedOut)
	}
	var result api.JobInfo
	if err := json.Unmarshal([]byte(output), &result); err != nil || result.Name != "demo" || result.Status != "Running" {
		t.Fatalf("timeout printed %q, want the latest demo state: %v", output, err)
	}
	close(requests)
	var waited bool
	for request := range requests {
		if strings.HasPrefix(request, "GET /api/v1/jobs/demo/wait") && strings.Contains(request, "uid=u1") {
			waited = true
		}
	}
	if !waited {
		t.Fatal("run --wait never polled the wait endpoint with the run's uid")
	}
}

// heph wait prints the latest state at a local timeout with exit 124, and reports a failed
// job with exit 1.
func TestJobWaitCLI(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	config := t.TempDir()
	wait := []string{"--json", "wait", "demo"}
	const get1 = "GET /api/v1/jobs/demo/wait?timeout_seconds=1"
	const get25 = "GET /api/v1/jobs/demo/wait?timeout_seconds=25"

	for _, tc := range []struct {
		name, status, diagnostic string
		code                     int
		args, requests           []string
	}{
		{name: "succeeded", status: "Succeeded", args: wait, requests: []string{get25}},
		// With --json the error line is a JSON object, so the quotes in the message are escaped.
		{name: "failed", status: "Failed", diagnostic: `job \"demo\" failed`, args: wait, requests: []string{get25}},
		{name: "timeout", status: "Running", diagnostic: "timed out", code: 124, args: append(slices.Clone(wait), "--wait-timeout=200ms"), requests: []string{get1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requests := make(chan string, len(tc.requests)+1)
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				request := r.Method + " " + r.URL.RequestURI()
				if r.URL.Path != "/api/v1/jobs/demo/wait" {
					http.NotFound(w, r)
					return
				}
				select {
				case requests <- request:
				default:
					t.Error("unexpected extra request", request)
					http.Error(w, "too many requests", http.StatusBadRequest)
					return
				}
				if r.Header.Get("Authorization") != "Bearer wait-fixture" {
					t.Error("missing fixture authorization")
				}
				fmt.Fprintf(w, `{"name":"demo","uid":"u1","status":%q,"created_at":"2026-12-03T00:00:00Z","pods":[]}`, tc.status)
			}))
			defer server.Close()

			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			args := append([]string{"-test.run=^TestJobWaitCLIProcess$", "--", "--server", server.URL}, tc.args...)
			cmd := exec.CommandContext(ctx, executable, args...)
			cert := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
			cmd.Env = append(os.Environ(), "XDG_CONFIG_HOME="+config, "HEPH_TOKEN=wait-fixture", "HEPH_GIT_TOKEN=", "HEPH_TEST_JOB_WAIT_CERT="+string(cert))
			var stdout, stderr bytes.Buffer
			cmd.Stdout, cmd.Stderr = &stdout, &stderr
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			err := cmd.Wait()
			wantCode := 0
			if tc.diagnostic != "" {
				wantCode = 1
			}
			if tc.code != 0 {
				wantCode = tc.code
			}
			exitCode := 0
			if err != nil {
				var exitErr *exec.ExitError
				if !errors.As(err, &exitErr) {
					t.Fatal(err)
				}
				exitCode = exitErr.ExitCode()
			}
			if exitCode != wantCode || !strings.Contains(stderr.String(), tc.diagnostic) {
				t.Fatalf("exit = %d, want %d, stdout = %q, stderr = %q", exitCode, wantCode, &stdout, &stderr)
			}
			var result api.JobInfo
			if err := json.Unmarshal(stdout.Bytes(), &result); err != nil {
				t.Fatalf("stdout must contain one JSON result: %v: %q", err, &stdout)
			}
			if result.Name != "demo" || result.Status != tc.status {
				t.Errorf("job = %q (%s), want demo (%s)", result.Name, result.Status, tc.status)
			}
			var got []string
			for len(requests) > 0 {
				got = append(got, <-requests)
			}
			if !slices.Equal(got, tc.requests) {
				t.Errorf("requests = %v, want %v", got, tc.requests)
			}
		})
	}
}
