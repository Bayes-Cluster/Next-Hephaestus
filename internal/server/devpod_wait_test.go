package server

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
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
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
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
