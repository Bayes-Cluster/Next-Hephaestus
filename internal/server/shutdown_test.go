package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path"
	"strings"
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
	"k8s.io/client-go/dynamic"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/remotecommand"
)

func TestStreamShutdownPreservesRequestContext(t *testing.T) {
	shutdown, stop := context.WithCancel(context.Background())
	defer stop()
	s := server{streamShutdown: shutdown}
	r := httptest.NewRequest("GET", "/", nil)
	stream, release := s.streamRequest(r)
	defer release()

	stop()
	select {
	case <-stream.Context().Done():
	case <-time.After(time.Second):
		t.Fatal("stream survived shutdown")
	}
	if err := r.Context().Err(); err != nil {
		t.Fatalf("ordinary request canceled: %v", err)
	}
}

func TestShutdownDrainsLongRequests(t *testing.T) {
	testLongRequestCancellation(t, false, false)
}

func TestRemoteMCPWaitRequestCancellation(t *testing.T) {
	testLongRequestCancellation(t, true, false)
}

func TestWorkflowWaitShutdown(t *testing.T) {
	testLongRequestCancellation(t, false, true)
}

func testLongRequestCancellation(t *testing.T, disconnectMCP, workflow bool) {
	t.Helper()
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
	p := &core.Pod{ObjectMeta: meta.ObjectMeta{Name: "studio-pod", Namespace: d.Namespace, Labels: labels,
		OwnerReferences: []meta.OwnerReference{*meta.NewControllerRef(rs, apps.SchemeGroupVersion.WithKind("ReplicaSet"))}},
		Status: core.PodStatus{Phase: core.PodRunning, Conditions: []core.PodCondition{{Type: core.PodReady, Status: core.ConditionTrue}}}}
	client := fake.NewSimpleClientset(d, rs, p)
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		tenant.KueueResource(cfg.Tenant.KueueAPIVersion, "workloads"): "WorkloadList",
	})

	started := make(chan string, 4)
	stopFixture := make(chan struct{})
	finishFinite := make(chan struct{})
	type release struct {
		name string
		err  error
	}
	released := make(chan release, 3)
	hold := func(ctx context.Context, name string) error {
		started <- name
		select {
		case <-ctx.Done():
		case <-stopFixture:
			return context.Canceled
		}
		released <- release{name, ctx.Err()}
		return ctx.Err()
	}
	upstream := &http.Client{
		Transport: shutdownTransport(func(r *http.Request) (*http.Response, error) {
			var body string
			switch name := path.Base(r.URL.Path); name {
			case "finite":
				started <- name
				select {
				case <-finishFinite:
				case <-r.Context().Done():
					return nil, r.Context().Err()
				case <-stopFixture:
					return nil, context.Canceled
				}
				body = `{"apiVersion":"jobset.x-k8s.io/v1alpha2","kind":"JobSet","metadata":{"name":"finite","labels":{"next-hephaestus.io/flavor":"cpu-small"}}}`
			case "pods":
				body = `{"apiVersion":"v1","kind":"PodList","items":[]}`
			case "jobs":
				body = `{"apiVersion":"batch/v1","kind":"JobList","items":[]}`
			case "workloads":
				body = `{"apiVersion":"kueue.x-k8s.io/v1beta1","kind":"WorkloadList","items":[]}`
			case "rest-wait", "mcp-wait":
				return nil, hold(r.Context(), name)
			default:
				t.Errorf("unexpected Kubernetes request: %s %s", r.Method, r.URL.Path)
				return nil, errors.New("unexpected Kubernetes request")
			}
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}},
				Body: io.NopCloser(strings.NewReader(body))}, nil
		}),
	}
	restConfig := &rest.Config{Host: "http://kubernetes.test"}
	jobsClient, err := kubernetes.NewForConfigAndClient(restConfig, upstream)
	if err != nil {
		t.Fatal(err)
	}
	upstreamDyn, err := dynamic.NewForConfigAndClient(restConfig, upstream)
	if err != nil {
		t.Fatal(err)
	}
	services := k8s.New(client, dyn, cfg)
	services.Jobs = k8s.New(jobsClient, upstreamDyn, cfg).Jobs
	waitPath := "/api/v1/jobs/rest-wait/wait?timeout_seconds=25"
	if workflow {
		workflowClient, err := dynamic.NewForConfigAndClient(restConfig, upstream)
		if err != nil {
			t.Fatal(err)
		}
		services.WorkflowService = k8s.New(client, workflowClient, cfg).WorkflowService
		waitPath = "/api/v1/workflows/rest-wait/wait?timeout_seconds=25"
	}
	backend := interactiveBackend{run: func(ctx context.Context, _, _ string, _ []string, _ remotecommand.StreamOptions) error {
		return hold(ctx, "exec")
	}}
	shutdown, stopStreams := context.WithCancel(t.Context())
	defer stopStreams()
	handler := New(cfg, verifier, tenant.New(client, dyn, cfg), services, nil, backend, Options{Store: phase4Store(t), StreamShutdown: shutdown})
	httpServer := httptest.NewServer(handler)
	defer httpServer.Close()
	defer close(stopFixture)
	ctx, cancelRequests := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancelRequests()
	type response struct {
		status int
		body   string
		err    error
	}
	start := func(method, target, body string) <-chan response {
		t.Helper()
		r, err := http.NewRequestWithContext(ctx, method, httpServer.URL+target, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		r.Header.Set("Authorization", "Bearer alice-token")
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Accept", "application/json, text/event-stream")
		done := make(chan response, 1)
		go func() {
			res, err := httpServer.Client().Do(r)
			if err != nil {
				done <- response{err: err}
				return
			}
			defer res.Body.Close()
			data, err := io.ReadAll(res.Body)
			done <- response{res.StatusCode, string(data), err}
		}()
		return done
	}
	const mcpCall = `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"wait_for_job","arguments":{"name":"mcp-wait","timeout_seconds":300}}}`
	if disconnectMCP {
		mcpWait := start(http.MethodPost, "/mcp", mcpCall)
		select {
		case <-started:
		case got := <-mcpWait:
			t.Fatalf("MCP wait returned before blocking: %+v", got)
		case <-ctx.Done():
			t.Fatal("MCP wait did not reach Kubernetes")
		}
		cancelRequests()
		select {
		case got := <-released:
			if !errors.Is(got.err, context.Canceled) {
				t.Fatalf("MCP downstream released with %v", got.err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("MCP wait survived client disconnect")
		}
		return
	}

	restWait := start(http.MethodGet, waitPath, "")
	mcpWait := start(http.MethodPost, "/mcp", mcpCall)
	exec := start(http.MethodPost, "/api/v1/devpods/studio/exec", `{"command":["wait"],"timeout_seconds":60}`)
	finite := start(http.MethodGet, "/api/v1/jobs/finite", "")
	waiting := map[string]bool{"rest-wait": true, "mcp-wait": true, "exec": true, "finite": true}
	for len(waiting) > 0 {
		select {
		case name := <-started:
			delete(waiting, name)
		case <-ctx.Done():
			t.Fatalf("requests did not reach fixture: %v", waiting)
		}
	}

	// Mirror the SIGTERM path: cancel streams, then let HTTP drain active requests.
	drain, cancelDrain := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancelDrain()
	draining := make(chan struct{})
	httpServer.Config.RegisterOnShutdown(func() { close(draining) })
	stopStreams()
	drained := make(chan error, 1)
	go func() { drained <- httpServer.Config.Shutdown(drain) }()
	for _, call := range []struct {
		name   string
		done   <-chan response
		status int
	}{
		{"rest-wait", restWait, http.StatusInternalServerError},
		{"mcp-wait", mcpWait, http.StatusOK},
		{"exec", exec, http.StatusBadGateway},
	} {
		select {
		case got := <-call.done:
			if got.err != nil || got.status != call.status {
				t.Errorf("%s response: %+v", call.name, got)
			}
			if call.name == "mcp-wait" {
				var reply struct {
					Result struct {
						IsError bool `json:"isError"`
					} `json:"result"`
				}
				if err := json.Unmarshal([]byte(got.body), &reply); err != nil || !reply.Result.IsError {
					t.Errorf("MCP cancellation response = %s, %v", got.body, err)
				}
			}
		case <-drain.Done():
			t.Errorf("%s did not finish within the drain budget", call.name)
		}
	}
	if t.Failed() {
		return
	}
	for range 3 {
		select {
		case got := <-released:
			if !errors.Is(got.err, context.Canceled) {
				t.Errorf("%s downstream released with %v", got.name, got.err)
			}
		case <-drain.Done():
			t.Fatal("downstream calls did not release within the drain budget")
		}
	}
	select {
	case <-draining:
	case <-drain.Done():
		t.Fatal("HTTP drain did not start")
	}
	close(finishFinite)
	select {
	case got := <-finite:
		var job api.JobInfo
		if err := json.Unmarshal([]byte(got.body), &job); err != nil || got.err != nil || got.status != http.StatusOK || job.Name != "finite" || job.Status != "Pending" {
			t.Errorf("finite response: %+v, decode error: %v", got, err)
		}
	case <-drain.Done():
		t.Fatal("finite request did not finish within the drain budget")
	}
	if err := <-drained; err != nil {
		t.Fatalf("HTTP drain failed: %v", err)
	}
}

type shutdownTransport func(*http.Request) (*http.Response, error)

func (f shutdownTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
