package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/auth"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/k8s"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/tenant"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	apps "k8s.io/api/apps/v1"
	core "k8s.io/api/core/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	types "k8s.io/apimachinery/pkg/types"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
	ktesting "k8s.io/client-go/testing"
)

// A DevPod wait returns the settled status at once, refuses a mismatched uid, and answers a
// timeout with the latest status instead of an error.
func TestDevPodWait(t *testing.T) {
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
	labels := map[string]string{"next-hephaestus.io/devpod": "studio", "next-hephaestus.io/kind": "devpod", "next-hephaestus.io/managed-by": "next-hephaestus"}
	d := &apps.Deployment{ObjectMeta: meta.ObjectMeta{Name: "studio", Namespace: "u-alice", UID: "deployment", Labels: labels}}
	rs := &apps.ReplicaSet{ObjectMeta: meta.ObjectMeta{Name: "rs", Namespace: d.Namespace, UID: "replicaset", Labels: labels,
		OwnerReferences: []meta.OwnerReference{*meta.NewControllerRef(d, apps.SchemeGroupVersion.WithKind("Deployment"))}}}
	pod := func(phase core.PodPhase, ready bool) *core.Pod {
		condition := core.PodCondition{Type: core.PodReady, Status: core.ConditionFalse}
		if ready {
			condition.Status = core.ConditionTrue
		}
		return &core.Pod{ObjectMeta: meta.ObjectMeta{Name: "studio-pod", Namespace: d.Namespace, Labels: labels,
			OwnerReferences: []meta.OwnerReference{*meta.NewControllerRef(rs, apps.SchemeGroupVersion.WithKind("ReplicaSet"))}},
			Status: core.PodStatus{Phase: phase, Conditions: []core.PodCondition{condition}}}
	}
	clientset := fake.NewSimpleClientset(d, rs, pod(core.PodPending, false))
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		tenant.KueueResource(cfg.Tenant.KueueAPIVersion, "workloads"): "WorkloadList",
	})
	services := k8s.New(clientset, dyn, cfg)
	handler := New(cfg, verifier, tenant.New(clientset, dyn, cfg), services, nil, nil, Options{Store: phase4Store(t)})
	server := httptest.NewServer(handler)
	defer server.Close()

	wait := func(t *testing.T, query string) (int, api.DevPodInfo, string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		r, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+"/api/v1/devpods/studio/wait"+query, nil)
		if err != nil {
			t.Fatal(err)
		}
		r.Header.Set("Authorization", "Bearer alice-token")
		res, err := server.Client().Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var out struct {
			api.DevPodInfo
			Error *api.Error `json:"error"`
		}
		body, err := io.ReadAll(res.Body)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(body, &out); err != nil {
			t.Fatalf("body %s: %v", body, err)
		}
		code := ""
		if out.Error != nil {
			code = out.Error.Code
		}
		return res.StatusCode, out.DevPodInfo, code
	}

	// A pending DevPod is transitional: the window expires and the latest status answers.
	start := time.Now()
	status, info, code := wait(t, "?timeout_seconds=1")
	if status != http.StatusOK || code != "" || info.Status != "Pending" || info.Name != "studio" {
		t.Fatalf("pending wait: status %d, code %q, info %+v", status, code, info)
	}
	if time.Since(start) < time.Second {
		t.Fatal("returned before the window expired")
	}

	// A mismatched uid is a conflict, before any waiting.
	if status, _, code = wait(t, "?timeout_seconds=1&uid=other"); status != http.StatusConflict || code != "CONFLICT" {
		t.Fatalf("uid wait: status %d, code %q", status, code)
	}

	// The pod becoming ready settles the wait at once.
	if err := clientset.CoreV1().Pods("u-alice").Delete(t.Context(), "studio-pod", meta.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := clientset.CoreV1().Pods("u-alice").Create(t.Context(), pod(core.PodRunning, true), meta.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	status, info, code = wait(t, "?timeout_seconds=1")
	if status != http.StatusOK || code != "" || info.Status != "Running" {
		t.Fatalf("running wait: status %d, code %q, info %+v", status, code, info)
	}
}

// A wait without a uid pins the first observed instance: deleting and recreating the
// DevPod under the same name answers CONFLICT instead of silently following the rebuild.
func TestDevPodWaitPinsTheObservedUID(t *testing.T) {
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
	labels := map[string]string{"next-hephaestus.io/devpod": "studio", "next-hephaestus.io/kind": "devpod", "next-hephaestus.io/managed-by": "next-hephaestus"}
	deployment := func(uid string) *apps.Deployment {
		return &apps.Deployment{ObjectMeta: meta.ObjectMeta{Name: "studio", Namespace: "u-alice", UID: types.UID(uid), Labels: labels}}
	}
	db := phase4Store(t)
	alice, err := db.UpsertIdentity(t.Context(), api.UserInfo{Issuer: "heph:dev-static", Subject: "alice", Username: "alice"}, true, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	clientset := fake.NewSimpleClientset(deployment("deployment"))
	reads := make(chan struct{}, 1)
	clientset.PrependReactor("get", "deployments", func(action ktesting.Action) (bool, runtime.Object, error) {
		select {
		case reads <- struct{}{}:
		default:
		}
		return false, nil, nil
	})
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		tenant.KueueResource(cfg.Tenant.KueueAPIVersion, "workloads"): "WorkloadList",
	})
	services := k8s.New(clientset, dyn, cfg)
	handler := New(cfg, verifier, tenant.New(clientset, dyn, cfg), services, nil, nil, Options{Store: db})
	server := httptest.NewServer(handler)
	defer server.Close()

	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		r, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+"/api/v1/devpods/studio/wait?timeout_seconds=20", nil)
		if err != nil {
			done <- httptest.NewRecorder()
			return
		}
		r.Header.Set("Authorization", "Bearer alice-token")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		done <- w
	}()
	select {
	case <-reads:
	case w := <-done:
		t.Fatalf("wait returned before reading the DevPod: %d %s", w.Code, w.Body)
	case <-time.After(2 * time.Second):
		t.Fatal("wait did not read the DevPod")
	}
	// The pin comes from this observation and nothing earlier: the wait is still running
	// here, so only the rebuild below can end it with a conflict.
	select {
	case w := <-done:
		t.Fatalf("wait answered before the rebuild: %d %s", w.Code, w.Body)
	case <-time.After(300 * time.Millisecond):
	}
	// The same name comes back as a different instance; the pinned uid refuses it.
	if err := clientset.AppsV1().Deployments("u-alice").Delete(t.Context(), "studio", meta.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := clientset.AppsV1().Deployments("u-alice").Create(t.Context(), deployment("redeployment"), meta.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	event := api.PlatformEvent{ResourceKind: api.KindDevPod, ResourceName: "studio", Kind: "devpod.updated", Severity: "info", Title: "wake"}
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

// A client-side read failure — the Kubernetes client's rate limiter — does not end the wait:
// the last observation is answered at the deadline, and with nothing observed the deadline
// answers UNAVAILABLE instead of letting the read error surface as INTERNAL.
func TestDevPodWaitSurvivesClientSideReadErrors(t *testing.T) {
	limiterErr := fmt.Errorf("client rate limiter Wait returned an error: rate: Wait(n=1) would exceed context deadline")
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
	labels := map[string]string{"next-hephaestus.io/devpod": "studio", "next-hephaestus.io/kind": "devpod", "next-hephaestus.io/managed-by": "next-hephaestus"}
	d := &apps.Deployment{ObjectMeta: meta.ObjectMeta{Name: "studio", Namespace: "u-alice", UID: "deployment", Labels: labels}}
	d.Spec.Template.Spec.Containers = []core.Container{{Ports: []core.ContainerPort{{ContainerPort: 8888}}}}

	t.Run("observation kept", func(t *testing.T) {
		db := phase4Store(t)
		alice, err := db.UpsertIdentity(t.Context(), api.UserInfo{Issuer: "heph:dev-static", Subject: "alice", Username: "alice"}, true, false, nil)
		if err != nil {
			t.Fatal(err)
		}
		clientset := fake.NewSimpleClientset(d)
		var gets atomic.Int64
		// After the first read (the observation) record an event for the tenant: the wait's
		// subscription wakes and re-reads, and the reactor fails that read with the limiter's
		// error — the branch under test.
		clientset.PrependReactor("get", "deployments", func(action ktesting.Action) (bool, runtime.Object, error) {
			if gets.Add(1) == 1 {
				event := api.PlatformEvent{ResourceKind: api.KindDevPod, ResourceName: "studio",
					Kind: "devpod.updated", Severity: "info", Title: "wake"}
				_ = db.RecordEvent(t.Context(), alice.ID, "wake-1", event)
			} else if gets.Load() > 1 {
				return true, nil, limiterErr
			}
			return false, nil, nil
		})
		dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
			tenant.KueueResource(cfg.Tenant.KueueAPIVersion, "workloads"): "WorkloadList",
		})
		services := k8s.New(clientset, dyn, cfg)
		handler := New(cfg, verifier, tenant.New(clientset, dyn, cfg), services, nil, nil, Options{Store: db})
		server := httptest.NewServer(handler)
		defer server.Close()

		r, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+"/api/v1/devpods/studio/wait?timeout_seconds=1", nil)
		if err != nil {
			t.Fatal(err)
		}
		r.Header.Set("Authorization", "Bearer alice-token")
		res, err := server.Client().Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var out struct {
			api.DevPodInfo
			Error *api.Error `json:"error"`
		}
		body, err := io.ReadAll(res.Body)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(body, &out); err != nil {
			t.Fatalf("body %s: %v", body, err)
		}
		if res.StatusCode != http.StatusOK || out.Error != nil || out.Name != "studio" || out.Status != "Queued" {
			t.Fatalf("observation wait: status %d, code %+v, info %+v, body %s", res.StatusCode, out.Error, out.DevPodInfo, body)
		}
		if gets.Load() < 2 {
			t.Fatalf("deployment gets = %d, want a failed re-read after the observation", gets.Load())
		}
	})

	t.Run("nothing observed answers unavailable", func(t *testing.T) {
		clientset := fake.NewSimpleClientset(d)
		clientset.PrependReactor("get", "deployments", func(action ktesting.Action) (bool, runtime.Object, error) {
			return true, nil, limiterErr
		})
		dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
			tenant.KueueResource(cfg.Tenant.KueueAPIVersion, "workloads"): "WorkloadList",
		})
		services := k8s.New(clientset, dyn, cfg)
		handler := New(cfg, verifier, tenant.New(clientset, dyn, cfg), services, nil, nil, Options{Store: phase4Store(t)})
		server := httptest.NewServer(handler)
		defer server.Close()

		r, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+"/api/v1/devpods/studio/wait?timeout_seconds=1", nil)
		if err != nil {
			t.Fatal(err)
		}
		r.Header.Set("Authorization", "Bearer alice-token")
		res, err := server.Client().Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		body, err := io.ReadAll(res.Body)
		if err != nil {
			t.Fatal(err)
		}
		var out struct {
			Error *api.Error `json:"error"`
		}
		_ = json.Unmarshal(body, &out)
		if res.StatusCode != http.StatusServiceUnavailable || out.Error == nil || out.Error.Code != "UNAVAILABLE" {
			t.Fatalf("unobserved wait: status %d, body %s, want UNAVAILABLE", res.StatusCode, body)
		}
	})
}
