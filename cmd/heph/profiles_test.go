package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	heph "github.com/Bayes-Cluster/Next-Hephaestus/internal/client"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
)

func TestDevCreateProfileFlagPrecedence(t *testing.T) {
	filename := filepath.Join(t.TempDir(), ".heph.yaml")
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
