package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/auth"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/client"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/k8s"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/mcp/stdio"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/tenant"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/dynamic"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"
)

func TestMCPWaitForWorkflow(t *testing.T) {
	for _, mode := range []string{"remote", "stdio"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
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
			db := phase4Store(t)
			alice, err := db.UpsertIdentity(ctx, api.UserInfo{Issuer: "heph:dev-static", Subject: "alice", Username: "alice"}, true, false, nil)
			if err != nil {
				t.Fatal(err)
			}
			firstRead := make(chan struct{}, 1)
			started := make(chan struct{})
			released := make(chan error, 1)
			var terminal atomic.Bool
			upstream, err := dynamic.NewForConfigAndClient(&rest.Config{Host: "http://kubernetes.test"}, &http.Client{
				Transport: shutdownTransport(func(r *http.Request) (*http.Response, error) {
					name, ok := strings.CutPrefix(r.URL.Path, "/apis/argoproj.io/v1alpha1/namespaces/u-alice/workflows/")
					if !ok || r.Method != http.MethodGet {
						return nil, fmt.Errorf("unexpected Kubernetes request: %s %s", r.Method, r.URL.Path)
					}
					status, phase := http.StatusOK, "Running"
					switch name {
					case "success":
						phase = "Succeeded"
					case "failure":
						phase = "Failed"
					case "error":
						phase = "Error"
					case "active":
						if terminal.Load() {
							phase = "Succeeded"
						} else {
							select {
							case firstRead <- struct{}{}:
							default:
							}
						}
					case "disconnect":
						close(started)
						select {
						case <-r.Context().Done():
							released <- r.Context().Err()
							return nil, r.Context().Err()
						case <-ctx.Done():
							return nil, ctx.Err()
						}
					case "missing":
						status = http.StatusNotFound
					case "running":
					default:
						return nil, fmt.Errorf("unexpected workflow %q", name)
					}
					body := fmt.Sprintf(`{"apiVersion":"argoproj.io/v1alpha1","kind":"Workflow","metadata":{"name":%q,"labels":{"next-hephaestus.io/managed-by":"next-hephaestus"}},"status":{"phase":%q}}`, name, phase)
					if status == http.StatusNotFound {
						body = `{"apiVersion":"v1","kind":"Status","status":"Failure","reason":"NotFound","code":404}`
					}
					return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}, nil
				}),
			})
			if err != nil {
				t.Fatal(err)
			}
			core := fake.NewSimpleClientset()
			dyn := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme())
			handler := New(cfg, verifier, tenant.New(core, dyn, cfg), k8s.New(core, upstream, cfg), nil, nil, Options{Store: db})
			server := httptest.NewServer(handler)
			defer server.Close()

			var transport sdk.Transport
			var disconnect func()
			if mode == "remote" {
				transport = &sdk.StreamableClientTransport{Endpoint: server.URL + "/mcp", HTTPClient: &http.Client{
					Transport: shutdownTransport(func(r *http.Request) (*http.Response, error) {
						req := r.Clone(r.Context())
						req.Header.Set("Authorization", "Bearer alice-token")
						return server.Client().Transport.RoundTrip(req)
					}),
				}}
			} else {
				restClient, err := client.NewClient(server.URL, func(context.Context) (string, string, error) { return "alice-token", "", nil })
				if err != nil {
					t.Fatal(err)
				}
				serverPipe, clientPipe := net.Pipe()
				defer serverPipe.Close()
				defer clientPipe.Close()
				disconnect = func() { _ = clientPipe.Close() }
				transport = &sdk.IOTransport{Reader: clientPipe, Writer: clientPipe}
				go func() {
					_ = stdio.Run(ctx, restClient, &sdk.IOTransport{Reader: serverPipe, Writer: serverPipe})
				}()
			}
			session, err := sdk.NewClient(&sdk.Implementation{Name: "workflow-wait-test"}, nil).Connect(ctx, transport, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer session.Close()
			list, err := session.ListTools(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.ContainsFunc(list.Tools, func(tool *sdk.Tool) bool { return tool.Name == "wait_for_workflow" }) {
				t.Fatal("tools/list omitted wait_for_workflow")
			}

			type reply struct {
				result *sdk.CallToolResult
				err    error
			}
			call := func(ctx context.Context, name string, timeout int) reply {
				result, err := session.CallTool(ctx, &sdk.CallToolParams{
					Name: "wait_for_workflow", Arguments: map[string]any{"name": name, "timeout_seconds": timeout},
				})
				return reply{result, err}
			}
			assertWorkflow := func(got reply, name, phase string) {
				t.Helper()
				var workflow api.WorkflowInfo
				if got.err != nil || got.result.IsError || len(got.result.Content) != 1 {
					t.Fatalf("wait for %s: %+v, %v", name, got.result, got.err)
				}
				data := got.result.Content[0].(*sdk.TextContent).Text
				if err := json.Unmarshal([]byte(data), &workflow); err != nil || workflow.Name != name || workflow.Status != phase {
					t.Fatalf("wait for %s: %s, want phase %s", name, data, phase)
				}
			}
			assertError := func(got reply, want string) {
				t.Helper()
				if got.err != nil || !got.result.IsError || len(got.result.Content) != 1 ||
					got.result.Content[0].(*sdk.TextContent).Text != want {
					t.Fatalf("want %q, got %+v, %v", want, got.result, got.err)
				}
			}
			for _, tc := range []struct{ name, phase string }{{"success", "Succeeded"}, {"failure", "Failed"}, {"error", "Error"}} {
				immediate, stop := context.WithTimeout(ctx, 2*time.Second)
				got := call(immediate, tc.name, 25)
				stop()
				assertWorkflow(got, tc.name, tc.phase)
			}
			// A bound above the old REST window is accepted in both modes, including stdio,
			// whose client loops REST windows; past the MCP bound is refused.
			assertWorkflow(call(ctx, "success", 26), "success", "Succeeded")
			for _, timeout := range []int{0, 301} {
				t.Run("timeout_"+strconv.Itoa(timeout), func(t *testing.T) {
					assertError(call(ctx, "success", timeout), "INVALID_ARGUMENT: timeout_seconds must be between 1 and 300")
				})
			}
			assertError(call(ctx, "missing", 25), "NOT_FOUND: resource not found")
			start := time.Now()
			assertWorkflow(call(ctx, "running", 1), "running", "Running")
			if time.Since(start) < time.Second {
				t.Fatal("returned a running workflow before the wait expired")
			}

			done := make(chan reply, 1)
			go func() { done <- call(ctx, "active", 25) }()
			select {
			case <-firstRead:
			case got := <-done:
				t.Fatalf("wait returned before reading the running workflow: %+v", got)
			case <-ctx.Done():
				t.Fatal("wait did not read the workflow")
			}
			terminal.Store(true)
			if err := db.RecordEvent(ctx, alice.ID, "workflow-completed", api.PlatformEvent{Kind: "workflow.succeeded", Severity: "info"}); err != nil {
				t.Fatal(err)
			}
			select {
			case got := <-done:
				assertWorkflow(got, "active", "Succeeded")
			case <-ctx.Done():
				t.Fatal("wait did not detect the terminal phase")
			}

			callCtx, stopCall := context.WithCancel(ctx)
			defer stopCall()
			go func() { done <- call(callCtx, "disconnect", 25) }()
			select {
			case <-started:
			case got := <-done:
				t.Fatalf("wait returned before blocking at Kubernetes: %+v", got)
			case <-ctx.Done():
				t.Fatal("wait did not reach Kubernetes")
			}
			if disconnect != nil {
				disconnect()
			} else {
				server.CloseClientConnections()
			}
			select {
			case err := <-released:
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("downstream released with %v", err)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("Kubernetes request survived MCP disconnect")
			}
			select {
			case <-done:
			case <-ctx.Done():
				t.Fatal("MCP call survived disconnect")
			}
		})
	}
}
