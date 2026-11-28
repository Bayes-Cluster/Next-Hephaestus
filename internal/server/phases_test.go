package server

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/auth"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/k8s"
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
	"k8s.io/client-go/tools/remotecommand"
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
		k8s.PyTorchJobs: "PyTorchJobList", tenant.KueueResource(cfg.Tenant.KueueAPIVersion, "workloads"): "WorkloadList",
		workflow: "WorkflowList",
	}, cq)
	logs := logSource(func(context.Context, string, string, core.PodLogOptions) (io.ReadCloser, error) {
		t.Fatal("a workflow with no pods must not open a log stream")
		return nil, nil
	})
	h := New(cfg, v, tenant.New(client, dyn, cfg), k8s.New(client, dyn, cfg), logs, nil)
	for _, tc := range []struct {
		method, path, user, request, response string
		status                                int
	}{
		{"GET", "devpods", "", "", "UNAUTHENTICATED", 401},
		{"POST", "devpods", "alice", `{"name":"dev","flavor":"cpu-small","image":"pytorch-cpu","ports":[8888]}`, `"status":"Queued"`, 201},
		{"GET", "devpods/dev", "bob", "", "NOT_FOUND", 404},
		{"GET", "devpods/dev/exec", "bob", "", "NOT_FOUND", 404},
		{"GET", "devpods/dev/proxy/8888/", "bob", "", "NOT_FOUND", 404},
		{"GET", "devpods/dev/proxy/6006/", "alice", "", "FORBIDDEN", 403},
		{"POST", "workflows", "alice", `{"name":"pipe","flavor":"cpu-small","image":"pytorch-cpu","steps":[{"name":"train","command":["true"]}]}`, `"name":"pipe"`, 201},
		{"POST", "workflows", "alice", `{"flavor":"cpu-small","manifest_yaml":"spec: {hostNetwork: true}"}`, "INVALID_ARGUMENT", 400},
		{"GET", "workflows/pipe", "bob", "", "NOT_FOUND", 404},
		{"GET", "workflows/pipe/logs?node=unrelated", "alice", "", "NOT_FOUND", 404},
		{"GET", "usage", "alice", "", `"active_devpods":1,"active_workflows":1`, 200},
		{"DELETE", "workflows/pipe", "alice", "", "", 204},
		{"DELETE", "devpods/dev", "alice", "", "", 204},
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
	}
}

type interactiveBackend struct {
	exec    func(context.Context, string, string, remotecommand.StreamOptions) error
	forward func(context.Context, string, string, int) (string, error)
}

func (b interactiveBackend) Exec(ctx context.Context, ns, pod string, opts remotecommand.StreamOptions) error {
	return b.exec(ctx, ns, pod, opts)
}

func (b interactiveBackend) Forward(ctx context.Context, ns, pod string, port int) (string, error) {
	return b.forward(ctx, ns, pod, port)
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
		Spec: apps.DeploymentSpec{Template: core.PodTemplateSpec{Spec: core.PodSpec{Containers: []core.Container{{Name: "pytorch", Ports: []core.ContainerPort{{ContainerPort: 8888}}}}}}}}
	rs := &apps.ReplicaSet{ObjectMeta: meta.ObjectMeta{Name: "rs", Namespace: "u-alice", UID: "replicaset", Labels: labels,
		OwnerReferences: []meta.OwnerReference{*meta.NewControllerRef(d, apps.SchemeGroupVersion.WithKind("Deployment"))}}}
	p := &core.Pod{ObjectMeta: meta.ObjectMeta{Name: "studio-pod", Namespace: "u-alice", Labels: labels,
		OwnerReferences: []meta.OwnerReference{*meta.NewControllerRef(rs, apps.SchemeGroupVersion.WithKind("ReplicaSet"))}},
		Status: core.PodStatus{Phase: core.PodRunning}}
	client := fake.NewSimpleClientset(d, rs, p)
	dyn := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme())
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
			return
		}
		http.SetCookie(w, &http.Cookie{Name: "app", Value: "test", Path: "/"})
		_, _ = io.WriteString(w, "notebook")
	}))
	defer app.Close()
	appURL, _ := url.Parse(app.URL)
	backend := interactiveBackend{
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
	h := httptest.NewServer(New(cfg, v, tenant.New(client, dyn, cfg), k8s.New(client, dyn, cfg), nil, backend))
	defer h.Close()
	headers := http.Header{"Authorization": {"Bearer alice-token"}, "X-Heph-Git-Token": {"test-git-token"}}
	headers.Set("Cookie", "heph_session=fixture; heph_app_token=fixture; heph_login=fixture; app_session=fixture")
	base := "/api/v1/devpods/studio"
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
	socket, _, err := websocket.DefaultDialer.Dial(address+path, headers)
	if err != nil {
		t.Fatal(err)
	}
	defer socket.Close()
	if err := socket.WriteMessage(websocket.TextMessage, []byte("kernel")); err != nil {
		t.Fatal(err)
	}
	if _, message, err := socket.ReadMessage(); err != nil || string(message) != "kernel" {
		t.Fatalf("proxied WebSocket = %q, %v", message, err)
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
		if ns != "u-alice" || pod != "pipe-train" || opts.Container != "main" || *opts.TailLines != 5 || !opts.Follow {
			t.Errorf("unexpected log target %s/%s, %+v", ns, pod, opts)
		}
		return io.NopCloser(strings.NewReader("trained\n")), nil
	})
	h := New(cfg, v, tenant.New(client, dyn, cfg), k8s.New(client, dyn, cfg), logs, nil)
	for _, tc := range []struct {
		node, want string
		status     int
	}{{"train", `data: {"pod":"pipe-train","line":"trained"}`, 200}, {"foreign", "NOT_FOUND", 404}} {
		req := httptest.NewRequest("GET", "/api/v1/workflows/pipe/logs?follow=true&tail_lines=5&node="+tc.node, nil)
		req.Header.Set("Authorization", "Bearer alice-token")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != tc.status || !strings.Contains(w.Body.String(), tc.want) {
			t.Errorf("logs for %s = %d %s", tc.node, w.Code, w.Body.String())
		}
	}
}
