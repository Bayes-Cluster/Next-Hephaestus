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
	"reflect"
	"strings"
	"testing"
	"time"

	heph "github.com/Bayes-Cluster/Next-Hephaestus/internal/client"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	"github.com/gorilla/websocket"
	"github.com/spf13/cobra"
)

func TestDevCreateRunsProfileSetup(t *testing.T) {
	for _, outcome := range []string{"done", "error"} {
		t.Run(outcome, func(t *testing.T) {
			const script = "pip install numpy"
			filename := filepath.Join(t.TempDir(), "heph.yaml")
			if err := os.WriteFile(filename, []byte("profiles:\n  train:\n    setup: "+script+"\n    run: python train.py\n"), 0600); err != nil {
				t.Fatal(err)
			}
			requests := make(chan string, 8)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests <- r.Method + " " + r.URL.RequestURI()
				switch r.URL.Path {
				case "/api/v1/devpods":
					_, _ = w.Write([]byte(`{"name":"studio"}`))
				case "/api/v1/devpods/studio/exec":
					upgrader := websocket.Upgrader{}
					conn, err := upgrader.Upgrade(w, r, nil)
					if err != nil {
						t.Error(err)
						return
					}
					defer conn.Close()
					var start api.TerminalStart
					if err := conn.ReadJSON(&start); err != nil || start.Stdin || start.TTY ||
						!reflect.DeepEqual(start.Command, []string{"/bin/sh", "-c", script}) {
						t.Errorf("unexpected setup frame: %+v, %v", start, err)
					}
					_ = conn.WriteJSON(api.TerminalMessage{Type: outcome, Message: "script failed"})
				default:
					t.Errorf("unexpected request: %s", r.URL)
				}
			}))
			defer server.Close()
			cmd := devCommand(func() (*heph.Client, error) { return heph.NewClient(server.URL, nil) })
			cmd.SetArgs([]string{"create", "studio", "--profile", "train", "--profile-file", filename, "--flavor", "cpu", "--image", "python"})
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			err := cmd.ExecuteContext(ctx)
			if outcome == "done" && err != nil {
				t.Fatal(err)
			}
			if outcome == "error" && (err == nil || !strings.Contains(err.Error(), "setup failed: script failed")) {
				t.Fatalf("unexpected setup error: %v", err)
			}
			if len(requests) != 2 || <-requests != "POST /api/v1/devpods" || <-requests != "GET /api/v1/devpods/studio/exec?stream=exec" {
				t.Fatal("expected one setup exec after creation")
			}
		})
	}
}

func TestProfileRunCommand(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := os.WriteFile("heph.yaml", []byte("profiles:\n  train:\n    setup: pip install -r requirements.txt\n    run: python train.py\n"), 0600); err != nil {
		t.Fatal(err)
	}
	cmd := &cobra.Command{}
	read := profileFlags(cmd)
	if err := cmd.ParseFlags([]string{"--profile", "train"}); err != nil {
		t.Fatal(err)
	}
	profile, err := read()
	if err != nil {
		t.Fatal(err)
	}
	if profile.Setup != "pip install -r requirements.txt" {
		t.Fatalf("setup = %q", profile.Setup)
	}
	for _, tc := range []struct{ args, want []string }{
		{nil, []string{"/bin/sh", "-c", "python train.py"}},
		{[]string{"python", "debug.py"}, []string{"python", "debug.py"}},
	} {
		got, err := profile.runCommand(tc.args)
		if err != nil || !reflect.DeepEqual(got, tc.want) {
			t.Fatalf("runCommand(%v) = %v, %v", tc.args, got, err)
		}
	}
	if _, err := (launchProfile{}).runCommand(nil); err == nil {
		t.Fatal("expected missing command error")
	}
}

func TestRunProfileCommand(t *testing.T) {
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
	if err := os.WriteFile("heph.yaml", []byte("profiles:\n  train:\n    setup: pip install numpy\n    run: |\n      cd examples &&\n      python train.py\n"), 0600); err != nil {
		t.Fatal(err)
	}
	requests := make(chan api.SubmitJobRequest, 4)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/v1/jobs" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
			http.NotFound(w, r)
			return
		}
		var req api.SubmitJobRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
		}
		requests <- req
		_, _ = w.Write([]byte(`{"name":"demo"}`))
	}))
	defer server.Close()
	transport := http.DefaultTransport
	http.DefaultTransport = server.Client().Transport
	t.Cleanup(func() { http.DefaultTransport = transport })
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("HEPH_TOKEN", "id-fixture")
	t.Setenv("HEPH_GIT_TOKEN", "git-fixture")
	t.Setenv("HEPH_SERVER", server.URL)
	for _, tc := range []struct {
		name string
		args []string
		want []string
	}{
		{"profile run", []string{"--profile", "train"}, []string{"/bin/sh", "-c", "cd examples &&\npython train.py\n"}},
		{"explicit command", []string{"--profile", "train", "--", "python", "debug.py"}, []string{"python", "debug.py"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			cmd := newRoot()
			cmd.SetOut(&out)
			cmd.SetErr(&out)
			cmd.SetArgs(append([]string{"--json", "run", "--flavor", "cpu", "--image", "python"}, tc.args...))
			if err := cmd.Execute(); err != nil {
				t.Fatal(err)
			}
			if req := <-requests; !reflect.DeepEqual(req.Command, tc.want) {
				t.Fatalf("command = %q, want %q", req.Command, tc.want)
			}
		})
	}
	var out bytes.Buffer
	cmd := newRoot()
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs([]string{"run"})
	if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "specify a command after --") || len(requests) != 0 {
		t.Fatalf("expected a missing command error before submission: %v", err)
	}
}

func TestDevCreateProfileFlagPrecedence(t *testing.T) {
	filename := filepath.Join(t.TempDir(), "heph.yaml")
	if err := os.WriteFile(filename, []byte(`profiles:
  notebook:
    flavor: profile-flavor
    image: profile-image
    mounts:
      - vol:models:/models
    env_secrets: [profile-token]
    env: {CACHE: enabled, LOG_LEVEL: warn}
    shm_size: 1Gi
    scratch_size: 2Gi
    mount_workspace: false
    ports: [8888]
    on_idle: off
    idle_timeout_minutes: 40
`), 0600); err != nil {
		t.Fatal(err)
	}
	requests := make(chan api.CreateDevPodRequest, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/api/v1/devpods" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		var req api.CreateDevPodRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
		}
		requests <- req
		_, _ = w.Write([]byte(`{}`))
	}))
	defer server.Close()
	cmd := devCommand(func() (*heph.Client, error) { return heph.NewClient(server.URL, nil) })
	cmd.SetArgs([]string{"create", "--profile", "notebook", "--profile-file", filename,
		"--flavor", "flag-flavor", "--env", "LOG_LEVEL=info", "--port", "6006",
		"--mount-workspace", "--env-secret", "flag-token", "--scratch-size", "4Gi", "--idle-timeout", "15"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	req := <-requests
	if req.Flavor != "flag-flavor" || req.Image != "profile-image" || req.SHMSize != "1Gi" || req.ScratchSize != "4Gi" ||
		req.MountWorkspace == nil || !*req.MountWorkspace || req.IdleTimeoutMinutes != 15 || req.OnIdle != "off" ||
		!reflect.DeepEqual(req.Env, map[string]string{"CACHE": "enabled", "LOG_LEVEL": "info"}) ||
		!reflect.DeepEqual(req.Ports, []int{6006}) || !reflect.DeepEqual(req.EnvSecrets, []string{"flag-token"}) ||
		!reflect.DeepEqual(req.Mounts, []api.MountSpec{{Type: "vol", Name: "models", MountPath: "/models"}}) {
		t.Fatalf("unexpected profile request: %+v", req)
	}
}
