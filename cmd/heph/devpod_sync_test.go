package main

import (
	"archive/tar"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/auth"
	heph "github.com/Bayes-Cluster/Next-Hephaestus/internal/client"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	"github.com/gorilla/websocket"
	"github.com/spf13/cobra"
	"golang.org/x/oauth2"
)

// syncControlPlane fakes the control plane behind commands that upload the workspace before
// running in the DevPod "studio". It reports every upload and command to events in the order
// the control plane receives them.
type syncControlPlane struct {
	rejectUpload bool   // answer uploads with 502
	ending       string // ending of a streamed command: "done" or "error"
	output       bool   // a streamed command writes to both streams before it ends
	events       chan string
}

func (p *syncControlPlane) serve(t *testing.T, w http.ResponseWriter, r *http.Request) {
	const name = "/api/v1/devpods/studio"
	switch r.Method + " " + r.URL.Path {
	case "POST " + name + "/sync":
		if p.rejectUpload {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		var files []string
		reader := tar.NewReader(r.Body)
		for {
			header, err := reader.Next()
			if err == io.EOF {
				break
			}
			if err != nil {
				t.Error(err)
				return
			}
			files = append(files, header.Name)
		}
		p.events <- fmt.Sprintf("upload %s %q", r.URL.Query().Get("dest"), files)
		w.WriteHeader(http.StatusNoContent)
	case "POST " + name + "/exec":
		var req api.DevPodExecRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		p.events <- fmt.Sprintf("exec %s %q", req.Workdir, req.Command)
		_ = json.NewEncoder(w).Encode(api.DevPodExecResult{Stdout: "hello\n"})
	case "GET " + name + "/exec":
		if r.URL.RawQuery != "stream=exec" {
			t.Errorf("unexpected exec query: %s", r.URL.RawQuery)
		}
		conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		var start api.TerminalStart
		if err := conn.ReadJSON(&start); err != nil || start.Type != "start" {
			t.Errorf("unexpected start frame: %+v, %v", start, err)
			return
		}
		p.events <- fmt.Sprintf("stream %s %q stdin=%t tty=%t", start.Workdir, start.Command, start.Stdin, start.TTY)
		if p.output {
			_ = conn.WriteJSON(api.TerminalMessage{Type: "stdout", Data: []byte("epoch 1\n")})
			_ = conn.WriteJSON(api.TerminalMessage{Type: "stderr", Data: []byte("warning\n")})
		}
		if p.ending == "error" {
			_ = conn.WriteJSON(api.TerminalMessage{Type: "error", Message: "DevPod command exited with status 3"})
		} else {
			_ = conn.WriteJSON(api.TerminalMessage{Type: "done"})
		}
	default:
		t.Errorf("unexpected request: %s %s", r.Method, r.URL)
		http.NotFound(w, r)
	}
}

// received returns the reports sent so far. Each report precedes the response that lets the
// client continue, so a finished command has reported everything it did.
func (p *syncControlPlane) received() []string {
	var events []string
	for {
		select {
		case event := <-p.events:
			events = append(events, event)
		default:
			return events
		}
	}
}

// writeSyncWorkspace fills the current directory with three files to upload, an ignored log, and
// a heph.yaml whose profile runs train.py.
func writeSyncWorkspace(t *testing.T) {
	t.Helper()
	for name, contents := range map[string]string{
		".gitignore": "*.log\n",
		"debug.log":  "ignored\n",
		"train.py":   "print('train')\n",
		"heph.yaml":  "profiles:\n  train:\n    run: python train.py\n",
	} {
		if err := os.WriteFile(name, []byte(contents), 0644); err != nil {
			t.Fatal(err)
		}
	}
}

func execRoot(client func() (*heph.Client, error)) *cobra.Command {
	root := &cobra.Command{Use: "heph", SilenceUsage: true, SilenceErrors: true}
	root.PersistentFlags().Bool("json", false, "")
	root.AddCommand(devCommand(client))
	return root
}

// uploadedWorkspace is what the control plane receives from writeSyncWorkspace's directory.
const uploadedWorkspace = `[".gitignore" "heph.yaml" "train.py"]`

func TestDevPodExecSync(t *testing.T) {
	for _, tc := range []struct {
		name         string
		args         []string
		rejectUpload bool
		wantErr      string
		want         []string
		wantOut      string
		wantErrOut   string
	}{
		{
			name:       "uploads before the command",
			args:       []string{"--sync", "studio", "--", "python", "train.py"},
			want:       []string{`upload /workspace ` + uploadedWorkspace, `exec /workspace ["python" "train.py"]`},
			wantOut:    "hello\n",
			wantErrOut: "Synced 3 files\n",
		},
		{
			name:       "working directory is the upload destination",
			args:       []string{"--sync", "-w", "/workspace/exp", "studio", "--", "true"},
			want:       []string{`upload /workspace/exp ` + uploadedWorkspace, `exec /workspace/exp ["true"]`},
			wantOut:    "hello\n",
			wantErrOut: "Synced 3 files\n",
		},
		{
			name:       "streamed command",
			args:       []string{"--sync", "-t", "studio", "--", "make"},
			want:       []string{`upload /workspace ` + uploadedWorkspace, `stream /workspace ["make"] stdin=false tty=true`},
			wantErrOut: "Synced 3 files\n",
		},
		{
			name:    "JSON output",
			args:    []string{"--json", "--sync", "studio", "--", "true"},
			want:    []string{`upload /workspace ` + uploadedWorkspace, `exec /workspace ["true"]`},
			wantOut: "{\n  \"stdout\": \"hello\\n\",\n  \"stderr\": \"\",\n  \"exit_code\": 0,\n  \"timed_out\": false,\n  \"truncated\": false,\n  \"duration_ms\": 0\n}\n",
		},
		{
			name:    "destination outside the workspace",
			args:    []string{"--sync", "-w", "/tmp", "studio", "--", "true"},
			wantErr: "destination must be /workspace or a normalized subdirectory",
		},
		{
			name:         "failed upload",
			args:         []string{"--sync", "studio", "--", "true"},
			rejectUpload: true,
			wantErr:      "HTTP 502",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Chdir(t.TempDir())
			writeSyncWorkspace(t)
			plane := &syncControlPlane{rejectUpload: tc.rejectUpload, events: make(chan string, 2)}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { plane.serve(t, w, r) }))
			defer server.Close()
			root := execRoot(func() (*heph.Client, error) { return heph.NewClient(server.URL, nil) })
			var out, outputErr bytes.Buffer
			root.SetOut(&out)
			root.SetErr(&outputErr)
			root.SetArgs(append([]string{"dev", "exec"}, tc.args...))
			err := root.Execute()
			if tc.wantErr == "" && err != nil || tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)) {
				t.Fatalf("exec error = %v, want %q", err, tc.wantErr)
			}
			if got := plane.received(); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("control plane received:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(tc.want, "\n"))
			}
			if out.String() != tc.wantOut || outputErr.String() != tc.wantErrOut {
				t.Fatalf("stdout = %q, stderr = %q; want %q, %q", out.String(), outputErr.String(), tc.wantOut, tc.wantErrOut)
			}
		})
	}
}

// signIn points the CLI root at a control plane address through saved credentials.
func signIn(t *testing.T, address string) {
	t.Helper()
	t.Setenv("HEPH_TOKEN", "")
	t.Setenv("HEPH_SERVER", address)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	path, err := auth.CredentialsPath()
	if err != nil {
		t.Fatal(err)
	}
	creds := auth.Credentials{Server: address, Issuer: address, ClientID: "fixture", IDToken: "id-fixture",
		IDExpiry: time.Now().Add(time.Hour), Token: &oauth2.Token{AccessToken: "login-fixture"}}
	if err := creds.Save(path); err != nil {
		t.Fatal(err)
	}
}

func TestRunInDevPod(t *testing.T) {
	for _, tc := range []struct {
		name       string
		server     bool // select the control plane with --server instead of the saved login
		args       []string
		ending     string
		wantErr    string
		want       []string
		wantOut    string
		wantErrOut string
	}{
		{
			name:       "profile run",
			args:       []string{"--dev", "studio", "--profile", "train"},
			want:       []string{`upload /workspace ` + uploadedWorkspace, `stream /workspace ["/bin/sh" "-c" "python train.py"] stdin=false tty=false`},
			wantOut:    "epoch 1\n",
			wantErrOut: "Synced 3 files\nwarning\n",
		},
		{
			name:       "server and profile file flags",
			server:     true,
			args:       []string{"--dev", "studio", "--profile-file", "heph.yaml", "--profile", "train"},
			want:       []string{`upload /workspace ` + uploadedWorkspace, `stream /workspace ["/bin/sh" "-c" "python train.py"] stdin=false tty=false`},
			wantOut:    "epoch 1\n",
			wantErrOut: "Synced 3 files\nwarning\n",
		},
		{
			name:       "explicit command",
			args:       []string{"--dev", "studio", "--profile", "train", "--", "python", "debug.py"},
			want:       []string{`upload /workspace ` + uploadedWorkspace, `stream /workspace ["python" "debug.py"] stdin=false tty=false`},
			wantOut:    "epoch 1\n",
			wantErrOut: "Synced 3 files\nwarning\n",
		},
		{
			name:       "failed command streams its output first",
			args:       []string{"--dev", "studio", "--profile", "train"},
			ending:     "error",
			wantErr:    "DevPod command exited with status 3",
			want:       []string{`upload /workspace ` + uploadedWorkspace, `stream /workspace ["/bin/sh" "-c" "python train.py"] stdin=false tty=false`},
			wantOut:    "epoch 1\n",
			wantErrOut: "Synced 3 files\nwarning\n",
		},
		{
			name:    "job flags",
			args:    []string{"--dev", "studio", "--profile", "train", "--follow", "--env", "A=1"},
			wantErr: "--env, --follow cannot be combined with --dev",
		},
		{
			name:    "JSON output",
			args:    []string{"--json", "--dev", "studio", "--profile", "train"},
			wantErr: "--json cannot be combined with --dev",
		},
		{
			name:    "empty DevPod name",
			args:    []string{"--dev=", "studio", "--", "true"},
			wantErr: "specify a non-empty --dev DevPod name",
		},
		{
			name:    "missing command",
			args:    []string{"--dev", "studio"},
			wantErr: "specify a command after --",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Chdir(t.TempDir())
			writeSyncWorkspace(t)
			plane := &syncControlPlane{ending: tc.ending, output: true, events: make(chan string, 2)}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { plane.serve(t, w, r) }))
			defer server.Close()
			cmd := newRoot()
			var out, outputErr bytes.Buffer
			cmd.SetOut(&out)
			cmd.SetErr(&outputErr)
			signIn(t, server.URL)
			var flags []string
			if tc.server {
				flags = []string{"--server", server.URL}
			}
			cmd.SetArgs(append(append(flags, "run"), tc.args...))
			err := cmd.Execute()
			if tc.wantErr == "" && err != nil || tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)) {
				t.Fatalf("run error = %v, want %q", err, tc.wantErr)
			}
			if got := plane.received(); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("control plane received:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(tc.want, "\n"))
			}
			if out.String() != tc.wantOut || outputErr.String() != tc.wantErrOut {
				t.Fatalf("stdout = %q, stderr = %q; want %q, %q", out.String(), outputErr.String(), tc.wantOut, tc.wantErrOut)
			}
		})
	}
}
