package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	heph "github.com/Bayes-Cluster/Next-Hephaestus/internal/client"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	"github.com/gorilla/websocket"
	"github.com/spf13/cobra"
)

const setupScript = "pip install numpy"

// setupControlPlane fakes the control plane behind `heph dev create --profile`. Its DevPod is
// starting, so exec answers NOT_READY for its first `starting` attempts (forever when negative)
// or stays silent. Once the DevPod is ready, exec records the setup start and ends it with
// `end`: done, error, or empty to drop the stream after the setup has started.
type setupControlPlane struct {
	starting  int32
	silent    bool
	end       string
	exec      atomic.Int32  // exec attempts answered or held
	starts    atomic.Int32  // setup start frames received
	contacted chan struct{} // signalled once the first exec attempt has been answered or held
}

func (p *setupControlPlane) contact() {
	select {
	case p.contacted <- struct{}{}:
	default:
	}
}

func (p *setupControlPlane) serve(t *testing.T, w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/api/v1/devpods":
		if r.Method != http.MethodPost {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL)
		}
		_, _ = w.Write([]byte(`{"name":"studio"}`))
	case "/api/v1/devpods/studio/exec":
		if r.Method != http.MethodGet || r.URL.RawQuery != "stream=exec" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL)
		}
		if attempt := p.exec.Add(1); p.silent || p.starting < 0 || attempt <= p.starting {
			if !p.silent {
				w.WriteHeader(http.StatusConflict)
				_, _ = w.Write([]byte(`{"error":{"code":"NOT_READY","message":"DevPod is Pending"}}`))
				p.contact()
				return
			}
			// A control plane that has not decided whether the DevPod is ready yet.
			p.contact()
			select {
			case <-r.Context().Done():
			case <-time.After(5 * time.Second):
			}
			return
		}
		conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		var start api.TerminalStart
		if err := conn.ReadJSON(&start); err != nil || start.Stdin || start.TTY ||
			!reflect.DeepEqual(start.Command, []string{"/bin/sh", "-c", setupScript}) {
			t.Errorf("unexpected setup frame: %+v, %v", start, err)
			return
		}
		p.starts.Add(1)
		switch p.end {
		case "done":
			_ = conn.WriteJSON(api.TerminalMessage{Type: "done"})
		case "error":
			_ = conn.WriteJSON(api.TerminalMessage{Type: "error", Message: "script failed"})
		}
	default:
		t.Errorf("unexpected request: %s %s", r.Method, r.URL)
	}
}

func (p *setupControlPlane) create(t *testing.T, ctx context.Context) error {
	t.Helper()
	// The CLI attaches the working directory's Git context like a submission; pin the
	// environment-credential mode so a local helper on this machine cannot answer.
	t.Setenv("HEPH_TOKEN", "id-fixture")
	t.Setenv("HEPH_GIT_TOKEN", "git-fixture")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { p.serve(t, w, r) }))
	t.Cleanup(server.Close)
	filename := filepath.Join(t.TempDir(), "heph.yaml")
	if err := os.WriteFile(filename, []byte("profiles:\n  train:\n    setup: "+setupScript+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	cmd := devCommand(func() (*heph.Client, error) { return heph.NewClient(server.URL, nil) })
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	cmd.SetArgs([]string{"create", "studio", "--profile", "train", "--profile-file", filename, "--flavor", "cpu", "--image", "python"})
	return cmd.ExecuteContext(ctx)
}

func TestDevCreateRunsProfileSetup(t *testing.T) {
	for _, tc := range []struct {
		name     string
		starting int32 // exec attempts answered NOT_READY before the DevPod becomes ready
		end      string
		wantErr  string
	}{
		{name: "done", end: "done"},
		{name: "error", end: "error", wantErr: "setup failed: script failed"},
		{name: "interrupted", wantErr: "interrupted before completion"},
		{name: "delayed readiness", starting: 1, end: "done"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := &setupControlPlane{starting: tc.starting, end: tc.end, contacted: make(chan struct{}, 1)}
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			err := p.create(t, ctx)
			if tc.wantErr == "" && err != nil {
				t.Fatal(err)
			}
			if tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)) {
				t.Fatalf("unexpected setup error: %v", err)
			}
			// Setup runs exactly once, whether or not the DevPod was ready on the first attempt,
			// and nothing runs it again once it has started or failed.
			if p.exec.Load() != tc.starting+1 || p.starts.Load() != 1 {
				t.Fatalf("exec attempts = %d, setup runs = %d, want %d and 1", p.exec.Load(), p.starts.Load(), tc.starting+1)
			}
		})
	}
}

func TestDevCreateStopsWaitingForSetup(t *testing.T) {
	for _, tc := range []struct {
		name     string
		starting int32
		silent   bool
		deadline time.Duration // end the readiness wait with a deadline instead of an interrupt
		want     error
	}{
		{name: "interrupted while starting", starting: -1, want: context.Canceled},
		{name: "interrupted while the control plane is silent", silent: true, want: context.Canceled},
		{name: "deadline passed while starting", starting: -1, deadline: 100 * time.Millisecond, want: context.DeadlineExceeded},
		{name: "deadline passed while the control plane is silent", silent: true, deadline: 100 * time.Millisecond, want: context.DeadlineExceeded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := &setupControlPlane{starting: tc.starting, silent: tc.silent, contacted: make(chan struct{}, 1)}
			guard, stop := context.WithTimeout(t.Context(), 10*time.Second)
			defer stop()
			var ctx context.Context
			var cancel context.CancelFunc
			if tc.deadline > 0 {
				ctx, cancel = context.WithTimeout(guard, tc.deadline)
			} else {
				ctx, cancel = context.WithCancel(guard)
				go func() {
					<-p.contacted
					cancel()
				}()
			}
			defer cancel()
			started := time.Now()
			err := p.create(t, ctx)
			if !errors.Is(err, tc.want) {
				t.Fatalf("create returned %v, want %v", err, tc.want)
			}
			// The wait ends with its context rather than a later poll or server answer, and the
			// setup never starts.
			if p.starts.Load() != 0 || time.Since(started) > time.Second {
				t.Fatalf("setup runs = %d after %s of waiting", p.starts.Load(), time.Since(started))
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
	// The CLI attaches the working directory's Git context like a submission; pin the
	// environment-credential mode so a local helper on this machine cannot answer.
	t.Setenv("HEPH_TOKEN", "id-fixture")
	t.Setenv("HEPH_GIT_TOKEN", "git-fixture")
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
    on_idle: delete
    idle_timeout_minutes: 40
    max_runtime_minutes: 240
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
		req.MountWorkspace == nil || !*req.MountWorkspace || req.IdleTimeoutMinutes != 15 || req.OnIdle != "delete" ||
		req.MaxRuntimeMinutes != 240 ||
		!reflect.DeepEqual(req.Env, map[string]string{"CACHE": "enabled", "LOG_LEVEL": "info"}) ||
		!reflect.DeepEqual(req.Ports, []int{6006}) || !reflect.DeepEqual(req.EnvSecrets, []string{"flag-token"}) ||
		!reflect.DeepEqual(req.Mounts, []api.MountSpec{{Type: "vol", Name: "models", MountPath: "/models"}}) {
		t.Fatalf("unexpected profile request: %+v", req)
	}
}

func TestDevUpdateRuntimeLimit(t *testing.T) {
	var got api.UpdateDevPodRequest
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPatch || r.URL.Path != "/api/v1/devpods/studio" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Error(err)
		}
		_, _ = w.Write([]byte(`{}`))
	}))
	defer server.Close()
	cmd := devCommand(func() (*heph.Client, error) { return heph.NewClient(server.URL, nil) })
	cmd.SetArgs([]string{"update", "studio", "--on-idle", "delete", "--max-runtime", "240"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	if got.OnIdle != "delete" || got.MaxRuntimeMinutes == nil || *got.MaxRuntimeMinutes != 240 || got.IdleTimeoutMinutes != nil {
		t.Fatalf("unexpected update request: %+v", got)
	}
}
