package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/auth"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/k8s"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/tenant"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	types "k8s.io/apimachinery/pkg/types"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
	ktesting "k8s.io/client-go/testing"
)

// A wait without a uid pins the first observed run: replacing the workflow under the same
// name answers CONFLICT instead of silently following the rebuild.
func TestWorkflowWaitPinsTheObservedUID(t *testing.T) {
	cfg, err := config.Load("../../configs/server.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Tenant.AutoApprove = true
	cfg.Auth.DevStaticTokens = map[string]string{"alice-token": "alice"}
	verifier, err := auth.NewStaticVerifier(cfg.Auth)
	if err != nil {
		t.Fatal(err)
	}
	workflow := func(name, uid, status string) *unstructured.Unstructured {
		obj := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "argoproj.io/v1alpha1", "kind": "Workflow",
			"status": map[string]any{"phase": status},
		}}
		obj.SetName(name)
		obj.SetNamespace("u-alice")
		obj.SetUID(types.UID(uid))
		obj.SetLabels(map[string]string{"next-hephaestus.io/managed-by": "next-hephaestus"})
		return obj
	}
	db := phase4Store(t)
	alice, err := db.UpsertIdentity(t.Context(), api.UserInfo{Issuer: "heph:dev-static", Subject: "alice", Username: "alice"}, true, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	dyn := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), workflow("active", "first", "Running"))
	client := fake.NewSimpleClientset()
	read := make(chan struct{}, 1)
	client.PrependReactor("list", "pods", func(action ktesting.Action) (bool, runtime.Object, error) {
		select {
		case read <- struct{}{}:
		default:
		}
		return false, nil, nil
	})
	shutdown, stop := context.WithCancel(t.Context())
	defer stop()
	handler := New(cfg, verifier, tenant.New(client, dyn, cfg), k8s.New(client, dyn, cfg), nil, nil,
		Options{Store: db, StreamShutdown: shutdown})
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/workflows/active/wait?timeout_seconds=20", nil)
		req.Header.Set("Authorization", "Bearer alice-token")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		done <- w
	}()
	select {
	case <-read:
	case w := <-done:
		t.Fatalf("wait returned before reading the workflow: %d %s", w.Code, w.Body)
	case <-time.After(2 * time.Second):
		t.Fatal("wait did not read the workflow")
	}
	// The same name comes back as a different run; the pinned uid refuses it.
	if err := dyn.Resource(k8s.Workflows).Namespace("u-alice").Delete(t.Context(), "active", meta.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := dyn.Resource(k8s.Workflows).Namespace("u-alice").Create(t.Context(), workflow("active", "rebuild", "Running"), meta.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	event := api.PlatformEvent{ResourceKind: api.KindWorkflow, ResourceName: "active", Kind: "workflow.updated", Severity: "info", Title: "wake"}
	if err := db.RecordEvent(t.Context(), alice.ID, "wake-pins", event); err != nil {
		t.Fatal(err)
	}
	select {
	case w := <-done:
		var out struct {
			Error *api.Error `json:"error"`
		}
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		if w.Code != http.StatusConflict || out.Error == nil || out.Error.Code != "CONFLICT" {
			t.Fatalf("pinned wait after rebuild = %d %s, want CONFLICT", w.Code, w.Body)
		}
	case <-time.After(8 * time.Second):
		t.Fatal("wait did not detect the rebuild")
	}
}

func TestWorkflowWait(t *testing.T) {
	cfg, err := config.Load("../../configs/server.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Tenant.AutoApprove = true
	cfg.Auth.DevStaticTokens = map[string]string{"alice-token": "alice", "bob-token": "bob"}
	verifier, err := auth.NewStaticVerifier(cfg.Auth)
	if err != nil {
		t.Fatal(err)
	}
	workflow := func(name, status string) *unstructured.Unstructured {
		obj := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "argoproj.io/v1alpha1", "kind": "Workflow",
			"status": map[string]any{"phase": status},
		}}
		obj.SetName(name)
		obj.SetNamespace("u-alice")
		obj.SetLabels(map[string]string{"next-hephaestus.io/managed-by": "next-hephaestus"})
		return obj
	}
	unmanaged := workflow("unmanaged", "Succeeded")
	unmanaged.SetLabels(nil)
	dyn := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(),
		workflow("success", "Succeeded"), workflow("failure", "Failed"), workflow("error", "Error"),
		workflow("active", "Running"), unmanaged)
	client := fake.NewSimpleClientset()
	read := make(chan struct{}, 1)
	client.PrependReactor("list", "pods", func(action ktesting.Action) (bool, runtime.Object, error) {
		if action.(ktesting.ListAction).GetListRestrictions().Labels.String() == "workflows.argoproj.io/workflow=active" {
			select {
			case read <- struct{}{}:
			default:
			}
		}
		return false, nil, nil
	})
	shutdown, stop := context.WithCancel(t.Context())
	defer stop()
	handler := New(cfg, verifier, tenant.New(client, dyn, cfg), k8s.New(client, dyn, cfg), nil, nil,
		Options{Store: phase4Store(t), StreamShutdown: shutdown})
	request := func(ctx context.Context, token, name, timeout string) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/v1/workflows/"+name+"/wait?timeout_seconds="+timeout, nil)
		req.Header.Set("Authorization", "Bearer "+token+"-token")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		return w
	}
	assertStatus := func(t *testing.T, w *httptest.ResponseRecorder, name, status string) {
		t.Helper()
		var got api.WorkflowInfo
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != http.StatusOK || got.Name != name || got.Status != status {
			t.Fatalf("wait for %s = %d %s, want %s", name, w.Code, w.Body, status)
		}
	}
	for _, tc := range []struct {
		name, status string
	}{
		{"success", "Succeeded"}, {"failure", "Failed"}, {"error", "Error"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()
			assertStatus(t, request(ctx, "alice", tc.name, "25"), tc.name, tc.status)
		})
	}
	t.Run("permission", func(t *testing.T) {
		for _, tc := range []struct{ token, name string }{{"bob", "success"}, {"alice", "unmanaged"}} {
			if w := request(t.Context(), tc.token, tc.name, "1"); w.Code != http.StatusNotFound {
				t.Errorf("%s waiting for %s: %d %s", tc.token, tc.name, w.Code, w.Body)
			}
		}
	})
	t.Run("timeout", func(t *testing.T) {
		for _, timeout := range []string{"", "0", "-1", "26", "1.5"} {
			if w := request(t.Context(), "alice", "success", timeout); w.Code != http.StatusBadRequest {
				t.Errorf("timeout %q: %d %s", timeout, w.Code, w.Body)
			}
		}
		start := time.Now()
		assertStatus(t, request(t.Context(), "alice", "active", "1"), "active", "Running")
		if time.Since(start) < time.Second {
			t.Fatal("wait returned before the timeout")
		}
	})
	startWait := func(t *testing.T, ctx context.Context) <-chan *httptest.ResponseRecorder {
		t.Helper()
		select {
		case <-read:
		default:
		}
		done := make(chan *httptest.ResponseRecorder, 1)
		go func() { done <- request(ctx, "alice", "active", "25") }()
		select {
		case <-read:
		case w := <-done:
			t.Fatalf("wait returned before reading the active workflow: %d %s", w.Code, w.Body)
		case <-time.After(2 * time.Second):
			t.Fatal("wait did not read the workflow")
		}
		return done
	}
	t.Run("poll for completion", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
		defer cancel()
		done := startWait(t, ctx)
		if _, err := dyn.Resource(k8s.Workflows).Namespace("u-alice").UpdateStatus(ctx, workflow("active", "Succeeded"), meta.UpdateOptions{}); err != nil {
			t.Fatal(err)
		}
		select {
		case w := <-done:
			assertStatus(t, w, "active", "Succeeded")
		case <-ctx.Done():
			t.Fatal("wait did not detect the terminal phase")
		}
		if _, err := dyn.Resource(k8s.Workflows).Namespace("u-alice").UpdateStatus(ctx, workflow("active", "Running"), meta.UpdateOptions{}); err != nil {
			t.Fatal(err)
		}
	})
	for _, reason := range []string{"request cancellation", "stream shutdown"} {
		t.Run(reason, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			done := startWait(t, ctx)
			if reason == "stream shutdown" {
				stop()
			} else {
				cancel()
			}
			select {
			case w := <-done:
				if w.Code == http.StatusOK {
					t.Errorf("canceled wait returned success: %s", w.Body)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("wait did not release")
			}
		})
	}
}
