package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/auth"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/k8s"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/tenant"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"k8s.io/apimachinery/pkg/runtime"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
)

func TestRemoteMCP(t *testing.T) {
	cfg, err := config.Load("../../configs/server.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Web.PublicURL = "https://heph.example.com"
	cfg.Auth.IssuerURL = "https://identity.example.com"
	cfg.Tenant.AutoApprove = true
	cfg.Auth.DevStaticTokens = map[string]string{"alice-token": "alice", "bob-token": "bob"}
	verifier, err := auth.NewStaticVerifier(cfg.Auth)
	if err != nil {
		t.Fatal(err)
	}
	db := phase4Store(t)
	alice, err := db.UpsertIdentity(t.Context(), api.UserInfo{Issuer: "heph:dev-static", Subject: "alice", Username: "alice"}, true, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	cookie, err := db.NewSession(t.Context(), alice.ID, nil, time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}

	client := fake.NewSimpleClientset()
	dyn := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme())
	handler := New(cfg, verifier, tenant.New(client, dyn, cfg), k8s.New(client, dyn, cfg), nil, nil, Options{Store: db})
	for _, path := range []string{"/.well-known/oauth-protected-resource", "/.well-known/oauth-protected-resource/mcp"} {
		res := checkRequest(t, handler, httptest.NewRequest(http.MethodGet, "http://internal.example.com"+path, nil), http.StatusOK, "")
		var got struct {
			Resource string   `json:"resource"`
			Issuers  []string `json:"authorization_servers"`
			Methods  []string `json:"bearer_methods_supported"`
		}
		if err := json.Unmarshal(res.Body.Bytes(), &got); err != nil || got.Resource != "https://heph.example.com/mcp" ||
			!slices.Equal(got.Issuers, []string{"https://identity.example.com"}) || !slices.Equal(got.Methods, []string{"header"}) {
			t.Fatalf("GET %s: %+v, %v", path, got, err)
		}
	}
	for _, tc := range []struct {
		name, token, cookie string
	}{
		{name: "anonymous"},
		{name: "cookie only", cookie: cookie},
		{name: "invalid bearer", token: "wrong-token", cookie: cookie},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
			req.Header.Set("Accept", "application/json, text/event-stream")
			req.Header.Set("Content-Type", "application/json")
			if tc.token != "" {
				req.Header.Set("Authorization", "Bearer "+tc.token)
			}
			if tc.cookie != "" {
				req.AddCookie(&http.Cookie{Name: auth.SessionCookie, Value: tc.cookie})
			}
			res := checkRequest(t, handler, req, http.StatusUnauthorized, "UNAUTHENTICATED")
			if got := res.Header().Get("WWW-Authenticate"); got != `Bearer realm="next-hephaestus-mcp", resource_metadata="https://heph.example.com/.well-known/oauth-protected-resource/mcp"` {
				t.Fatalf("unexpected Bearer challenge: %q", got)
			}
		})
	}

	// Drive the actual SDK client through the real router without a listening socket.
	session := func(token string) *sdk.ClientSession {
		t.Helper()
		client := sdk.NewClient(&sdk.Implementation{Name: "test"}, nil)
		transport := &sdk.StreamableClientTransport{Endpoint: "http://test/mcp", HTTPClient: &http.Client{
			Transport: remoteFixtureTransport{handler: handler, token: token},
		}}
		session, err := client.Connect(t.Context(), transport, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = session.Close() })
		return session
	}
	aliceSession := session("alice-token")
	list, err := aliceSession.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"submit_job", "create_devpod", "update_devpod", "list_volumes", "list_data", "list_secrets", "get_billing_summary"} {
		if !slices.ContainsFunc(list.Tools, func(tool *sdk.Tool) bool { return tool.Name == name }) {
			t.Errorf("missing remote tool %s", name)
		}
	}
	if slices.ContainsFunc(list.Tools, func(tool *sdk.Tool) bool { return tool.Name == "sync" }) {
		t.Error("remote tools include local workspace sync")
	}

	call := func(session *sdk.ClientSession, name string, args map[string]any) string {
		t.Helper()
		result, err := session.CallTool(t.Context(), &sdk.CallToolParams{Name: name, Arguments: args})
		if err != nil || result.IsError || len(result.Content) != 1 {
			t.Fatalf("%s: %+v, %v", name, result, err)
		}
		return result.Content[0].(*sdk.TextContent).Text
	}
	var volume api.VolumeInfo
	if err := json.Unmarshal([]byte(call(aliceSession, "create_volume", map[string]any{"name": "studio", "size": "1Gi"})), &volume); err != nil || volume.Name != "studio" {
		t.Fatalf("create_volume result = %+v, %v", volume, err)
	}
	if volumes := call(session("bob-token"), "list_volumes", nil); volumes != "[]" {
		t.Fatalf("Bob's volumes = %q", volumes)
	}
}

type remoteFixtureTransport struct {
	handler http.Handler
	token   string
}

func (t remoteFixtureTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+t.token)
	w := httptest.NewRecorder()
	t.handler.ServeHTTP(w, r)
	return w.Result(), nil
}
