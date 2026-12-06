package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/auth"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/k8s"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/store"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/tenant"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	"github.com/gorilla/websocket"
	apps "k8s.io/api/apps/v1"
	core "k8s.io/api/core/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
	ktesting "k8s.io/client-go/testing"
	"k8s.io/client-go/tools/remotecommand"
	utilexec "k8s.io/client-go/util/exec"
	"k8s.io/utils/ptr"
)

func TestPhaseEndpoints(t *testing.T) {
	cfg, err := config.Load("../../configs/server.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Datasets = nil
	cfg.Auth.DevStaticTokens = map[string]string{"alice-token": "alice", "bob-token": "bob"}
	v, err := auth.NewStaticVerifier(cfg.Auth)
	if err != nil {
		t.Fatal(err)
	}
	cq := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": cfg.Tenant.KueueAPIVersion, "kind": "ClusterQueue",
		"metadata": map[string]any{"name": cfg.Tenant.DefaultClusterQueue},
	}}
	client := fake.NewSimpleClientset()
	workflow := schema.GroupVersionResource{Group: "argoproj.io", Version: "v1alpha1", Resource: "workflows"}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		k8s.JobSets: "JobSetList", tenant.KueueResource(cfg.Tenant.KueueAPIVersion, "workloads"): "WorkloadList",
		workflow: "WorkflowList",
	}, cq)
	logs := logSource(func(context.Context, string, string, core.PodLogOptions) (io.ReadCloser, error) {
		t.Fatal("a workflow with no pods must not open a log stream")
		return nil, nil
	})
	dsn := filepath.Join(t.TempDir(), "usage.db")
	db, err := store.Open(t.Context(), "sqlite", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if err := db.SeedCatalog(t.Context(), cfg); err != nil {
		t.Fatal(err)
	}
	joinGroup(t, db, "alice", "lab")
	alice := joinGroup(t, db, "alice", "other")
	h := New(cfg, v, tenant.New(client, dyn, cfg), k8s.New(client, dyn, cfg), logs, nil, Options{Store: db})
	flavor := api.FlavorInfo{Name: "new-flavor", IsolationProfile: "new-profile"}
	if err := db.MutateFlavor(t.Context(), flavor, "create", "admin", api.RateCard{}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		method, path, user, request, response string
		status                                int
	}{
		{"GET", "devpods", "", "", "UNAUTHENTICATED", 401},
		{"POST", "devpods", "alice", `{"name":"dev","flavor":"cpu-small","image":"pytorch-cpu","ports":[8888]}`, `"status":"Queued"`, 201},
		{"GET", "devpods/dev", "bob", "", "NOT_FOUND", 404},
		{"GET", "devpods/dev/metrics", "bob", "", "NOT_FOUND", 404},
		{"GET", "devpods/dev/metrics", "alice", "", `"name":"dev","pods":[]`, 200},
		{"GET", "devpods/dev/exec", "bob", "", "NOT_FOUND", 404},
		{"GET", "devpods/dev/proxy/8888/", "bob", "", "NOT_FOUND", 404},
		{"GET", "devpods/dev/proxy/6006/", "alice", "", "FORBIDDEN", 403},
		{"POST", "workflows", "alice", `{"name":"pipe","flavor":"cpu-small","image":"pytorch-cpu","steps":[{"name":"train","command":["true"]}]}`, `"name":"pipe"`, 201},
		{"POST", "workflows", "alice", `{"flavor":"cpu-small","manifest_yaml":"spec: {hostNetwork: true}"}`, "INVALID_ARGUMENT", 400},
		{"GET", "workflows/pipe", "bob", "", "NOT_FOUND", 404},
		{"GET", "workflows/pipe/logs?node=unrelated", "alice", "", "NOT_FOUND", 404},
		{"GET", "usage", "alice", "", `"active_devpods":1,"active_workflows":1`, 200},
		{"GET", "usage", "alice", "", `"isolation_profiles":["new-profile"]`, 200},
		{"POST", "workflows/pipe/terminate", "", "", "UNAUTHENTICATED", 401},
		{"POST", "workflows/pipe/terminate", "bob", "", "NOT_FOUND", 404},
		{"POST", "workflows/pipe/terminate", "alice", "", "", 204},
		{"POST", "workflows/pipe/terminate", "alice", "", "", 204},
		{"GET", "workflows", "alice", "", `"name":"pipe"`, 200},
		{"GET", "workflows", "bob", "", "[]", 200},
		{"GET", "workflows/pipe", "alice", "", `"name":"pipe"`, 200},
		{"DELETE", "workflows/pipe", "alice", "", "", 204},
		{"GET", "workflows/pipe", "alice", "", "NOT_FOUND", 404},
		{"DELETE", "devpods/dev", "alice", "", "", 204},
		{"POST", "devpods", "alice", `{"name":"sandbox","flavor":"cpu-small","image":"pytorch-cpu","on_idle":"delete","idle_timeout_minutes":15,"max_runtime_minutes":240}`, `"on_idle":"delete","idle_timeout_minutes":15,"max_runtime_minutes":240`, 201},
		{"POST", "devpods", "alice", `{"name":"invalid","flavor":"cpu-small","image":"pytorch-cpu","max_runtime_minutes":-1}`, "INVALID_ARGUMENT", 400},
		{"PATCH", "devpods/sandbox", "alice", `{"on_idle":"pause"}`, "INVALID_ARGUMENT", 400},
		{"PATCH", "devpods/sandbox", "alice", `{"max_runtime_minutes":60}`, `"on_idle":"delete","idle_timeout_minutes":15,"max_runtime_minutes":60`, 200},
	} {
		req := httptest.NewRequest(tc.method, "/api/v1/"+tc.path, strings.NewReader(tc.request))
		if tc.user != "" {
			req.Header.Set("Authorization", "Bearer "+tc.user+"-token")
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != tc.status || !strings.Contains(w.Body.String(), tc.response) {
			t.Errorf("%s %s as %s = %d %s, want %d containing %q", tc.method, tc.path, tc.user, w.Code, w.Body.String(), tc.status, tc.response)
		}
		if tc.path == "workflows/pipe/terminate" && tc.status == http.StatusNoContent {
			obj, err := dyn.Resource(workflow).Namespace("u-alice").Get(t.Context(), "pipe", meta.GetOptions{})
			if err != nil {
				t.Fatal(err)
			}
			shutdown, _, _ := unstructured.NestedString(obj.Object, "spec", "shutdown")
			if shutdown != "Terminate" {
				t.Errorf("workflow shutdown = %q, want Terminate", shutdown)
			}
		}
	}

	t.Run("usage isolates groups", func(t *testing.T) {
		ctx := t.Context()
		bear := func(method, path, user, body string) *http.Request {
			req := httptest.NewRequest(method, path, strings.NewReader(body))
			req.Header.Set("Authorization", "Bearer "+user+"-token")
			return req
		}
		checkRequest(t, h, bear("DELETE", "/api/v1/devpods/sandbox", "alice", ""), 204, "")
		for _, group := range []string{"lab", "other"} {
			for path, fields := range map[string]string{
				"jobs":      `"command":["true"],"git":{"repo_url":"https://github.com/org/repo.git","commit_sha":"0123456789012345678901234567890123456789"}`,
				"devpods":   `"ports":[8888]`,
				"workflows": `"steps":[{"name":"train","command":["true"]}]`,
			} {
				body := fmt.Sprintf(`{"name":%q,"group":%q,"flavor":"cpu-small","image":"pytorch-cpu",%s}`, "scoped-"+group, group, fields)
				checkRequest(t, h, bear("POST", "/api/v1/"+path, "alice", body), 201, "")
			}
		}
		removeGroup := []byte(`{"metadata":{"labels":{"next-hephaestus.io/group":null}}}`)
		if _, err := dyn.Resource(k8s.JobSets).Namespace("u-alice").Patch(ctx, "scoped-lab", "application/merge-patch+json", removeGroup, meta.PatchOptions{}); err != nil {
			t.Fatal(err)
		}
		if _, err := client.AppsV1().Deployments("u-alice").Patch(ctx, "scoped-lab", "application/merge-patch+json", removeGroup, meta.PatchOptions{}); err != nil {
			t.Fatal(err)
		}
		if _, err := dyn.Resource(workflow).Namespace("u-alice").Patch(ctx, "scoped-lab", "application/merge-patch+json", removeGroup, meta.PatchOptions{}); err != nil {
			t.Fatal(err)
		}
		assertCounts := func(t *testing.T, query string, want int) {
			t.Helper()
			w := httptest.NewRecorder()
			h.ServeHTTP(w, bear("GET", "/api/v1/usage"+query, "alice", ""))
			var got api.UsageSummary
			if err := json.Unmarshal(w.Body.Bytes(), &got); w.Code != 200 || err != nil {
				t.Fatalf("usage%s: %d %s", query, w.Code, w.Body)
			}
			if got.ActiveJobs != want || got.ActiveDevPods != want || got.ActiveWorkflows != want {
				t.Errorf("usage%s: jobs=%d devpods=%d workflows=%d, want %d each", query, got.ActiveJobs, got.ActiveDevPods, got.ActiveWorkflows, want)
			}
		}
		t.Run("unlabeled workloads without migration ownership are excluded", func(t *testing.T) {
			assertCounts(t, "", 1)
			assertCounts(t, "?group=lab", 0)
		})
		raw, err := sql.Open("sqlite", dsn)
		if err != nil {
			t.Fatal(err)
		}
		defer raw.Close()
		if _, err := raw.ExecContext(ctx, "INSERT INTO legacy_workload_groups VALUES (?, 'lab')", alice.ID); err != nil {
			t.Fatal(err)
		}
		assertCounts(t, "", 1)
		assertCounts(t, "?group=lab", 1)
		checkRequest(t, h, bear("GET", "/api/v1/usage?group=lab", "bob", ""), 404, "NOT_FOUND")
	})

	t.Run("DevPod delete checks instance UID", func(t *testing.T) {
		const name = "protected"
		const path = "/api/v1/devpods/" + name
		request := func(method, path, body string, status int, content string) {
			t.Helper()
			r := httptest.NewRequest(method, path, strings.NewReader(body))
			r.Header.Set("Authorization", "Bearer alice-token")
			checkRequest(t, h, r, status, content)
		}
		request("POST", "/api/v1/devpods", `{"name":"protected","flavor":"cpu-small","image":"pytorch-cpu"}`, 201, "")
		deployments := client.AppsV1().Deployments("u-alice")
		pod, err := deployments.Get(t.Context(), name, meta.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if err := deployments.Delete(t.Context(), name, meta.DeleteOptions{}); err != nil {
			t.Fatal(err)
		}
		pod.UID = "new-instance"
		pod.ResourceVersion = ""
		if _, err := deployments.Create(t.Context(), pod, meta.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
		client.ClearActions()
		request("DELETE", path+"?uid=old-instance", "", 409, `"code":"CONFLICT"`)
		for _, action := range client.Actions() {
			if action.Matches("delete", "deployments") {
				t.Fatal("stale confirmation attempted to delete a Deployment")
			}
		}
		request("GET", path, "", 200, `"uid":"new-instance"`)
		request("DELETE", path+"?uid=new-instance", "", 204, "")
		for _, action := range client.Actions() {
			if action.Matches("delete", "deployments") {
				preconditions := action.(ktesting.DeleteAction).GetDeleteOptions().Preconditions
				if preconditions == nil || preconditions.UID == nil || *preconditions.UID != pod.UID {
					t.Fatalf("delete preconditions = %+v, want UID %s", preconditions, pod.UID)
				}
				return
			}
		}
		t.Fatal("confirmed replacement did not trigger a Deployment delete")
	})
}

func TestDevPodWakePolicy(t *testing.T) {
	cfg, err := config.Load("../../configs/server.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Datasets = nil
	cfg.Auth.DevStaticTokens = map[string]string{"alice-token": "alice"}
	cfg.Billing.Mode = "prepaid"
	v, err := auth.NewStaticVerifier(cfg.Auth)
	if err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(t.Context(), "sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.SeedCatalog(t.Context(), cfg); err != nil {
		t.Fatal(err)
	}
	// The hold follows the group a DevPod was created under, read from its label.
	u := joinGroup(t, db, "alice", "lab")
	client := fake.NewSimpleClientset()
	dyn := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme())
	manager := k8s.New(client, dyn, cfg)
	if err := manager.Transfers.ConfigureData(db); err != nil {
		t.Fatal(err)
	}
	h := New(cfg, v, tenant.New(client, dyn, cfg), manager, nil, nil, Options{Store: db})
	if _, err := manager.DevPods.CreateDevPod(config.WithGroup(t.Context(), api.Group{ID: "lab"}), u.Namespace, api.CreateDevPodRequest{
		Name: "studio", Flavor: "cpu-small", Image: "pytorch-cpu", Ports: []int{8888},
	}); err != nil {
		t.Fatal(err)
	}
	deployments := client.AppsV1().Deployments(u.Namespace)
	for _, state := range []string{"idle", "manual", "billing_hold", "legacy", "suspended", "warning"} {
		if state == "suspended" {
			if _, err := db.Credit(t.Context(), "lab", "adjustment", -10, "", "test", ""); err != nil {
				t.Fatal(err)
			}
			if _, err := db.AdvanceArrears(t.Context(), u.CreatedAt.AddDate(1, 0, 0), 0); err != nil {
				t.Fatal(err)
			}
		}
		if state == "warning" {
			for _, amount := range []int64{10, -10} {
				if _, err := db.Credit(t.Context(), "lab", "adjustment", amount, "", "test", ""); err != nil {
					t.Fatal(err)
				}
			}
		}
		for _, route := range []struct {
			method, path, body string
			explicit           bool
		}{
			{"GET", "/proxy/8888/", "", false},
			{"GET", "/exec", "", false},
			{"POST", "/exec", `{"command":["true"]}`, false},
			{"POST", "/start", "", true},
			{"PATCH", "", `{"flavor":"cpu-small"}`, true},
		} {
			t.Run(state+" "+route.method+route.path, func(t *testing.T) {
				d, err := deployments.Get(t.Context(), "studio", meta.GetOptions{})
				if err != nil {
					t.Fatal(err)
				}
				reason := state
				switch state {
				case "legacy":
					reason = ""
				case "suspended", "warning":
					reason = "idle"
				}
				d.Annotations["next-hephaestus.io/stop-reason"] = reason
				d.Spec.Replicas = ptr.To(int32(0))
				if _, err := deployments.Update(t.Context(), d, meta.UpdateOptions{}); err != nil {
					t.Fatal(err)
				}
				req := httptest.NewRequest(route.method, "/api/v1/devpods/studio"+route.path, strings.NewReader(route.body))
				req.Header.Set("Authorization", "Bearer alice-token")
				if route.method == "GET" && route.path == "/exec" {
					req.Header.Set("Connection", "Upgrade")
					req.Header.Set("Upgrade", "websocket")
				}
				w := httptest.NewRecorder()
				h.ServeHTTP(w, req)
				want, code, replicas := 409, "DEV_POD_STOPPED", int32(0)
				switch {
				case state == "billing_hold" || state == "suspended":
					want, code = 402, "BILLING_HOLD"
				case state == "warning" && route.method == "PATCH":
					want, code = 402, "INSUFFICIENT_BALANCE"
				case route.explicit:
					want, code = 200, ""
					if route.path == "/start" {
						replicas = 1
					}
				case reason == "idle":
					want, code, replicas = 409, "NOT_READY", 1
				}
				actual, err := deployments.Get(t.Context(), "studio", meta.GetOptions{})
				if err != nil || w.Code != want || !strings.Contains(w.Body.String(), code) || ptr.Deref(actual.Spec.Replicas, -1) != replicas {
					t.Fatalf("response = %d %s, deployment lookup err = %v; want %d %s with %d replicas", w.Code, w.Body, err, want, code, replicas)
				}
			})
		}
	}
}

type interactiveBackend struct {
	exec    func(context.Context, string, string, remotecommand.StreamOptions) error
	forward func(context.Context, string, string, int) (string, error)
	run     func(context.Context, string, string, []string, remotecommand.StreamOptions) error
}

func (b interactiveBackend) Exec(ctx context.Context, ns, pod string, opts remotecommand.StreamOptions) error {
	return b.exec(ctx, ns, pod, opts)
}

func (b interactiveBackend) Forward(ctx context.Context, ns, pod string, port int) (string, error) {
	return b.forward(ctx, ns, pod, port)
}

func (b interactiveBackend) Run(ctx context.Context, ns, pod string, argv []string, opts remotecommand.StreamOptions) error {
	return b.run(ctx, ns, pod, argv, opts)
}

func TestDevPodLogs(t *testing.T) {
	cfg, err := config.Load("../../configs/server.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Datasets = nil
	cfg.Auth.DevStaticTokens = map[string]string{"alice-token": "alice", "bob-token": "bob"}
	v, err := auth.NewStaticVerifier(cfg.Auth)
	if err != nil {
		t.Fatal(err)
	}
	labels := map[string]string{"next-hephaestus.io/devpod": "studio", "next-hephaestus.io/kind": "devpod", "next-hephaestus.io/managed-by": "next-hephaestus"}
	d := &apps.Deployment{ObjectMeta: meta.ObjectMeta{Name: "studio", Namespace: "u-alice", UID: "deployment", Labels: labels}}
	rs := &apps.ReplicaSet{ObjectMeta: meta.ObjectMeta{Name: "rs", Namespace: d.Namespace, UID: "rs", Labels: labels,
		OwnerReferences: []meta.OwnerReference{*meta.NewControllerRef(d, apps.SchemeGroupVersion.WithKind("Deployment"))}}}
	p := &core.Pod{ObjectMeta: meta.ObjectMeta{Name: "studio-pod", Namespace: d.Namespace, Labels: labels,
		OwnerReferences: []meta.OwnerReference{*meta.NewControllerRef(rs, apps.SchemeGroupVersion.WithKind("ReplicaSet"))}},
		Status: core.PodStatus{ContainerStatuses: []core.ContainerStatus{{State: core.ContainerState{Waiting: &core.ContainerStateWaiting{Reason: "CrashLoopBackOff"}}}}}}
	unowned := &core.Pod{ObjectMeta: meta.ObjectMeta{Name: "unowned", Namespace: d.Namespace, Labels: labels, CreationTimestamp: meta.Now()}}
	client := fake.NewSimpleClientset(d, rs, p, unowned)
	dyn := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme())
	logs := logSource(func(_ context.Context, ns, pod string, opts core.PodLogOptions) (io.ReadCloser, error) {
		if ns != d.Namespace || pod != p.Name || opts.TailLines == nil || *opts.TailLines != 7 {
			t.Errorf("unexpected log request for %s/%s: %#v", ns, pod, opts)
		}
		return io.NopCloser(strings.NewReader("startup failed\n")), nil
	})
	h := New(cfg, v, tenant.New(client, dyn, cfg), k8s.New(client, dyn, cfg), logs, nil)
	for _, tc := range []struct {
		token, query, want string
		status             int
	}{
		{"alice-token", "?tail_lines=7", "startup failed\n", 200},
		{"alice-token", "?tail_lines=7&follow=true", `data: {"pod":"studio-pod","line":"startup failed"}`, 200},
		{"alice-token", "?tail_lines=-1", "INVALID_ARGUMENT", 400},
		{"bob-token", "?tail_lines=7", "NOT_FOUND", 404},
	} {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/devpods/studio/logs"+tc.query, nil)
		req.Header.Set("Authorization", "Bearer "+tc.token)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != tc.status || !strings.Contains(w.Body.String(), tc.want) {
			t.Errorf("%s as %s: got %d %s, want %d containing %q", tc.query, tc.token, w.Code, w.Body, tc.status, tc.want)
		}
	}

	t.Run("follow shutdown", func(t *testing.T) {
		shutdown, stop := context.WithCancel(context.Background())
		defer stop()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		reader, writer := io.Pipe()
		defer writer.Close()
		defer reader.Close()
		opened := make(chan struct{})
		logs := logSource(func(_ context.Context, _, _ string, _ core.PodLogOptions) (io.ReadCloser, error) {
			close(opened)
			return reader, nil
		})
		h := New(cfg, v, tenant.New(client, dyn, cfg), k8s.New(client, dyn, cfg), logs, nil, Options{StreamShutdown: shutdown})
		req := httptest.NewRequest(http.MethodGet, "/api/v1/devpods/studio/logs?follow=true", nil).WithContext(ctx)
		req.Header.Set("Authorization", "Bearer alice-token")
		w := httptest.NewRecorder()
		done := make(chan struct{})
		go func() {
			defer close(done)
			h.ServeHTTP(w, req)
		}()
		select {
		case <-opened:
		case <-time.After(3 * time.Second):
			t.Fatal("upstream log stream did not open")
		}
		stop()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Fatal("follow handler did not return after shutdown")
		}
		if w.Code != http.StatusOK || w.Header().Get("Content-Type") != "text/event-stream" {
			t.Fatalf("unexpected follow response: %d %v", w.Code, w.Header())
		}
		if _, err := writer.Write(nil); !errors.Is(err, io.ErrClosedPipe) {
			t.Fatalf("upstream log reader was not closed: %v", err)
		}
	})
}

func TestDevPodTerminalAndHTTPProxy(t *testing.T) {
	cfg, err := config.Load("../../configs/server.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Datasets = nil
	cfg.Auth.DevStaticTokens = map[string]string{"alice-token": "alice"}
	v, err := auth.NewStaticVerifier(cfg.Auth)
	if err != nil {
		t.Fatal(err)
	}
	labels := map[string]string{"next-hephaestus.io/devpod": "studio", "next-hephaestus.io/kind": "devpod", "next-hephaestus.io/managed-by": "next-hephaestus"}
	d := &apps.Deployment{ObjectMeta: meta.ObjectMeta{Name: "studio", Namespace: "u-alice", UID: "deployment", Labels: labels},
		Spec: apps.DeploymentSpec{Template: core.PodTemplateSpec{Spec: core.PodSpec{Containers: []core.Container{{Name: "workload", Ports: []core.ContainerPort{{ContainerPort: 8888}}}}}}}}
	rs := &apps.ReplicaSet{ObjectMeta: meta.ObjectMeta{Name: "rs", Namespace: "u-alice", UID: "replicaset", Labels: labels,
		OwnerReferences: []meta.OwnerReference{*meta.NewControllerRef(d, apps.SchemeGroupVersion.WithKind("Deployment"))}}}
	p := &core.Pod{ObjectMeta: meta.ObjectMeta{Name: "studio-pod", Namespace: "u-alice", Labels: labels,
		OwnerReferences: []meta.OwnerReference{*meta.NewControllerRef(rs, apps.SchemeGroupVersion.WithKind("ReplicaSet"))}},
		Status: core.PodStatus{Phase: core.PodRunning}}
	client := fake.NewSimpleClientset(d, rs, p)
	dyn := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme())
	shutdown, stopStreams := context.WithCancel(context.Background())
	defer stopStreams()
	finiteStarted := make(chan struct{})
	finiteRelease := make(chan struct{})
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/events":
			w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
			_, _ = io.WriteString(w, "data: ready\n\n")
			w.(http.Flusher).Flush()
			<-r.Context().Done()
			return
		case "/finite":
			close(finiteStarted)
			select {
			case <-finiteRelease:
				_, _ = io.WriteString(w, "finished")
			case <-r.Context().Done():
			}
			return
		}
		if r.Host != "127.0.0.1:8888" {
			t.Errorf("application Host = %q", r.Host)
		}
		if r.URL.Path == "/redirect" {
			w.Header().Set("Location", "http://"+r.Host+"/notebooks/a%2Fb?view=1")
			w.WriteHeader(http.StatusFound)
			return
		}
		if r.URL.Path != "/lab" || r.URL.Query().Get("path") != "notebook" ||
			r.Header.Get("Authorization") != "" || r.Header.Get("X-Heph-Git-Token") != "" {
			t.Errorf("unexpected proxied request %s with credential headers present = %v", r.URL, r.Header.Get("Authorization") != "")
		}
		for _, name := range []string{"heph_session", "heph_app_token", "heph_login"} {
			if _, err := r.Cookie(name); err != http.ErrNoCookie {
				t.Errorf("proxied control plane cookie %s", name)
			}
		}
		if c, err := r.Cookie("app_session"); err != nil || c.Value != "fixture" {
			t.Error("app cookie missing upstream")
		}
		if websocket.IsWebSocketUpgrade(r) {
			if r.Header.Get("Origin") != "http://"+r.Host {
				t.Errorf("application Origin = %q", r.Header.Get("Origin"))
			}
			upgrader := websocket.Upgrader{}
			ws, err := upgrader.Upgrade(w, r, nil)
			if err != nil {
				t.Error(err)
				return
			}
			defer ws.Close()
			mt, data, err := ws.ReadMessage()
			if err != nil {
				t.Error(err)
				return
			}
			_ = ws.WriteMessage(mt, data)
			_, _, _ = ws.ReadMessage()
			return
		}
		http.SetCookie(w, &http.Cookie{Name: "app", Value: "test", Path: "/"})
		_, _ = io.WriteString(w, "notebook")
	}))
	defer app.Close()
	appURL, _ := url.Parse(app.URL)
	backend := interactiveBackend{
		run: func(ctx context.Context, ns, pod string, argv []string, opts remotecommand.StreamOptions) error {
			if slices.Equal(argv, []string{"cat", "-"}) {
				if opts.Stdin == nil || opts.Tty || opts.Stderr == nil {
					return errors.New("invalid pipe options")
				}
				_, err := io.Copy(opts.Stdout, opts.Stdin)
				return err
			}
			if ns != "u-alice" || pod != "studio-pod" || opts.Tty || opts.Stdin != nil || opts.Stdout == nil || opts.Stderr == nil {
				t.Error("non-interactive command did not use independent output streams")
				return errors.New("wrong exec target or options")
			}
			switch {
			case slices.Equal(argv, []string{"wait"}):
				_, _ = io.WriteString(opts.Stdout, "ok")
				<-ctx.Done()
				return ctx.Err()
			case len(argv) == 7 && argv[0] == "/bin/sh" && argv[4] == "/workspace/test dir" && slices.Equal(argv[5:], []string{"test-command", "; literal"}):
				_, _ = io.Copy(opts.Stdout, io.LimitReader(strings.NewReader("output"), 6))
				_, _ = io.WriteString(opts.Stderr, "err")
				return utilexec.CodeExitError{Err: errors.New("failed"), Code: 7}
			default:
				t.Errorf("unexpected argv %q", argv)
				return errors.New("unexpected argv")
			}
		},
		exec: func(ctx context.Context, ns, pod string, opts remotecommand.StreamOptions) error {
			if ns != "u-alice" || pod != "studio-pod" || !opts.Tty {
				t.Errorf("invalid terminal session: %s/%s", ns, pod)
			}
			size := opts.TerminalSizeQueue.Next()
			if size == nil || size.Width != 100 || size.Height != 40 {
				t.Errorf("terminal size = %+v", size)
				return ctx.Err()
			}
			buf := make([]byte, 2)
			if _, err := io.ReadFull(opts.Stdin, buf); err != nil {
				return err
			}
			_, err := opts.Stdout.Write(buf)
			return err
		},
		forward: func(_ context.Context, ns, pod string, port int) (string, error) {
			if ns != "u-alice" || pod != "studio-pod" || port != 8888 {
				t.Errorf("invalid forwarding target %s/%s:%d", ns, pod, port)
			}
			return appURL.Host, nil
		},
	}
	h := httptest.NewServer(New(cfg, v, tenant.New(client, dyn, cfg), k8s.New(client, dyn, cfg), nil, backend, Options{StreamShutdown: shutdown}))
	defer h.Close()
	headers := http.Header{"Authorization": {"Bearer alice-token"}, "X-Heph-Git-Token": {"test-git-token"}}
	headers.Set("Cookie", "heph_session=fixture; heph_app_token=fixture; heph_login=fixture; app_session=fixture")
	base := "/api/v1/devpods/studio"
	waiting, err := http.NewRequest(http.MethodGet, h.URL+base+"/proxy/8888/", nil)
	if err != nil {
		t.Fatal(err)
	}
	waiting.Header = headers
	waitingResponse, err := h.Client().Do(waiting)
	if err != nil {
		t.Fatal(err)
	}
	waitingResponse.Body.Close()
	if waitingResponse.StatusCode != http.StatusConflict {
		t.Errorf("proxy with an unready running Pod = %d, want 409", waitingResponse.StatusCode)
	}
	p.Status.Conditions = []core.PodCondition{{Type: core.PodReady, Status: core.ConditionTrue}}
	if _, err := client.CoreV1().Pods(p.Namespace).UpdateStatus(t.Context(), p, meta.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	query := url.Values{"stream": {"exec"}}
	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(h.URL, "http")+base+"/exec?"+query.Encode(), headers)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	if err := conn.WriteJSON(map[string]any{"type": "start", "command": []string{"cat", "-"}, "stdin": true}); err != nil {
		t.Fatal(err)
	}
	for _, msg := range []api.TerminalMessage{{Type: "stdin", Data: []byte("piped")}, {Type: "stdin-eof"}} {
		if err := conn.WriteJSON(msg); err != nil {
			t.Fatal(err)
		}
	}
	var frame api.TerminalMessage
	if err := conn.ReadJSON(&frame); err != nil || frame.Type != "stdout" || string(frame.Data) != "piped" {
		t.Fatalf("pipe output = %+v, %v", frame, err)
	}
	if err := conn.ReadJSON(&frame); err != nil || frame.Type != "done" {
		t.Fatalf("pipe completion = %+v, %v", frame, err)
	}
	for _, tc := range []struct {
		body               string
		stdout, stderr     string
		exit               int
		timeout, truncated bool
	}{
		{`{"command":["test-command","; literal"],"workdir":"/workspace/test dir","max_output_bytes":4}`, "outp", "err", 7, false, true},
		{`{"command":["wait"],"timeout_seconds":1}`, "ok", "", -1, true, false},
	} {
		req, err := http.NewRequest(http.MethodPost, h.URL+base+"/exec", strings.NewReader(tc.body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer alice-token")
		resp, err := h.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		var out api.DevPodExecResult
		err = json.NewDecoder(resp.Body).Decode(&out)
		_ = resp.Body.Close()
		if err != nil || resp.StatusCode != 200 || out.Stdout != tc.stdout || out.Stderr != tc.stderr ||
			out.ExitCode != tc.exit || out.TimedOut != tc.timeout || out.Truncated != tc.truncated || (tc.timeout && out.DurationMS < 1000) {
			t.Fatalf("exec %s: HTTP %d, output %+v, err %v", tc.body, resp.StatusCode, out, err)
		}
	}
	address := "ws" + strings.TrimPrefix(h.URL, "http")
	terminal, _, err := websocket.DefaultDialer.Dial(address+base+"/exec", headers)
	if err != nil {
		t.Fatal(err)
	}
	defer terminal.Close()
	for _, msg := range []api.TerminalMessage{{Type: "resize", Width: 100, Height: 40}, {Type: "stdin", Data: []byte{0xff, 'a'}}} {
		if err := terminal.WriteJSON(msg); err != nil {
			t.Fatal(err)
		}
	}
	var result api.TerminalMessage
	if err := terminal.ReadJSON(&result); err != nil || result.Type != "stdout" || string(result.Data) != "\xffa" {
		t.Fatalf("terminal output = %+v, %v", result, err)
	}
	path := base + "/proxy/8888/lab?path=notebook"
	req, err := http.NewRequest(http.MethodGet, h.URL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header = headers
	resp, err := h.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 || string(body) != "notebook" || !strings.Contains(resp.Header.Get("Set-Cookie"), "Path="+base+"/proxy/8888/") {
		t.Fatalf("proxy status/body/cookie = %d %q %q", resp.StatusCode, body, resp.Header.Get("Set-Cookie"))
	}
	redirect, err := http.NewRequest(http.MethodGet, h.URL+base+"/proxy/8888/redirect", nil)
	if err != nil {
		t.Fatal(err)
	}
	redirect.Header = headers
	noRedirect := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	redirectResponse, err := noRedirect.Do(redirect)
	if err != nil {
		t.Fatal(err)
	}
	redirectResponse.Body.Close()
	if got, want := redirectResponse.Header.Get("Location"), base+"/proxy/8888/notebooks/a%2Fb?view=1"; got != want {
		t.Errorf("proxied redirect = %q, want %q", got, want)
	}
	headers = headers.Clone()
	headers.Set("Origin", h.URL)
	socket, _, err := websocket.DefaultDialer.Dial(address+path, headers)
	if err != nil {
		t.Fatal(err)
	}
	defer socket.Close()
	if err := socket.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := socket.WriteMessage(websocket.TextMessage, []byte("kernel")); err != nil {
		t.Fatal(err)
	}
	if _, message, err := socket.ReadMessage(); err != nil || string(message) != "kernel" {
		t.Fatalf("proxied WebSocket = %q, %v", message, err)
	}
	testCtx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	get := func(path string) (*http.Response, error) {
		req, err := http.NewRequestWithContext(testCtx, http.MethodGet, h.URL+base+"/proxy/8888/"+path, nil)
		if err != nil {
			return nil, err
		}
		req.Header = headers
		return h.Client().Do(req)
	}
	events, err := get("events")
	if err != nil {
		t.Fatal(err)
	}
	defer events.Body.Close()
	if events.StatusCode != http.StatusOK {
		t.Fatalf("event stream status = %d", events.StatusCode)
	}
	ready := make([]byte, len("data: ready\n\n"))
	if _, err := io.ReadFull(events.Body, ready); err != nil || string(ready) != "data: ready\n\n" {
		t.Fatalf("event stream readiness = %q, %v", ready, err)
	}
	finiteDone := make(chan string, 1)
	go func() {
		resp, err := get("finite")
		if err != nil {
			finiteDone <- err.Error()
			return
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		finiteDone <- fmt.Sprintf("%d %s %v", resp.StatusCode, body, err)
	}()
	select {
	case <-finiteStarted:
	case <-testCtx.Done():
		t.Fatal("finite request did not reach upstream")
	}
	stopStreams()
	if err := socket.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := socket.ReadMessage(); err == nil || os.IsTimeout(err) {
		t.Fatalf("WebSocket did not close promptly: %v", err)
	}
	if _, err := events.Body.Read(ready); err == nil || testCtx.Err() != nil {
		t.Fatalf("event stream did not close promptly: %v", err)
	}
	close(finiteRelease)
	if got := <-finiteDone; got != "200 finished <nil>" {
		t.Fatalf("finite request did not drain: %s", got)
	}
	updated, err := client.AppsV1().Deployments("u-alice").Get(context.Background(), "studio", meta.GetOptions{})
	if err != nil || updated.Annotations["next-hephaestus.io/last-active"] == "" {
		t.Fatalf("proxy did not record activity: %+v, %v", updated, err)
	}
}

func TestWorkflowNodeLogsRequirePodOwnership(t *testing.T) {
	cfg, err := config.Load("../../configs/server.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Datasets = nil
	cfg.Auth.DevStaticTokens = map[string]string{"alice-token": "alice"}
	v, err := auth.NewStaticVerifier(cfg.Auth)
	if err != nil {
		t.Fatal(err)
	}
	obj := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "argoproj.io/v1alpha1", "kind": "Workflow",
		"status": map[string]any{"phase": "Running", "nodes": map[string]any{
			"node-id": map[string]any{"displayName": "train", "type": "Pod", "phase": "Running"},
			"fake-id": map[string]any{"displayName": "foreign", "type": "Pod", "phase": "Running"},
		}},
	}}
	obj.SetNamespace("u-alice")
	obj.SetName("pipe")
	obj.SetUID("workflow-uid")
	obj.SetLabels(map[string]string{"next-hephaestus.io/managed-by": "next-hephaestus"})
	fakePod := func(pod, id string, owned bool) *core.Pod {
		p := &core.Pod{ObjectMeta: meta.ObjectMeta{Name: pod, Namespace: "u-alice",
			Labels:      map[string]string{"workflows.argoproj.io/workflow": "pipe"},
			Annotations: map[string]string{"workflows.argoproj.io/node-id": id}}}
		if owned {
			p.OwnerReferences = []meta.OwnerReference{{APIVersion: "argoproj.io/v1alpha1", Kind: "Workflow", Name: "pipe", UID: obj.GetUID(), Controller: ptr.To(true)}}
		}
		return p
	}
	client := fake.NewSimpleClientset(fakePod("pipe-train", "node-id", true), fakePod("unrelated", "fake-id", false))
	dyn := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), obj)
	logs := logSource(func(_ context.Context, ns, pod string, opts core.PodLogOptions) (io.ReadCloser, error) {
		if ns != "u-alice" || pod != "pipe-train" || opts.Container != "main" || *opts.TailLines != 5 {
			t.Errorf("unexpected log target %s/%s, %+v", ns, pod, opts)
		}
		return io.NopCloser(strings.NewReader("trained\n")), nil
	})
	h := New(cfg, v, tenant.New(client, dyn, cfg), k8s.New(client, dyn, cfg), logs, nil)
	for _, tc := range []struct {
		query, contentType, want string
		status                   int
	}{
		{"follow=true&node=train", "text/event-stream", `data: {"pod":"pipe-train","line":"trained"}`, 200},
		{"node=node-id", "text/plain", "trained\n", 200},
		{"follow=true&node=foreign", "application/json", "NOT_FOUND", 404},
	} {
		req := httptest.NewRequest("GET", "/api/v1/workflows/pipe/logs?tail_lines=5&"+tc.query, nil)
		req.Header.Set("Authorization", "Bearer alice-token")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != tc.status || !strings.HasPrefix(w.Header().Get("Content-Type"), tc.contentType) || !strings.Contains(w.Body.String(), tc.want) {
			t.Errorf("logs for %s = %d %s %s", tc.query, w.Code, w.Header().Get("Content-Type"), w.Body.String())
		}
	}
	req := httptest.NewRequest("GET", "/api/v1/workflows/pipe", nil)
	req.Header.Set("Authorization", "Bearer alice-token")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	var info api.WorkflowInfo
	if err := json.NewDecoder(w.Body).Decode(&info); w.Code != http.StatusOK || err != nil {
		t.Fatalf("get workflow = %d, %v", w.Code, err)
	}
	if info.Status != "Running" || !slices.Contains(info.Nodes, api.WorkflowNode{
		ID: "node-id", DisplayName: "train", Type: "Pod", Phase: "Running", PodName: "pipe-train",
	}) {
		t.Errorf("get workflow returned %+v", info)
	}
}
