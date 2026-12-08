package server

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"runtime/debug"
	"slices"
	"strconv"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/auth"
	hephmcp "github.com/Bayes-Cluster/Next-Hephaestus/internal/mcp"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

type remoteCallerKey struct{}

const protectedResourcePath = "/.well-known/oauth-protected-resource"

func (s server) registerRemoteMCP(mux *routes) {
	metadata := func(w http.ResponseWriter, r *http.Request) {
		origin := s.mcpOrigin(r)
		if origin == "" {
			writeError(w, http.StatusBadRequest, "INVALID_ARGUMENT", "invalid MCP origin")
			return
		}
		out := struct {
			Resource             string   `json:"resource"`
			AuthorizationServers []string `json:"authorization_servers,omitempty"`
			BearerMethods        []string `json:"bearer_methods_supported"`
		}{Resource: origin + "/mcp", BearerMethods: []string{"header"}}
		if s.cfg.Auth.IssuerURL != "" {
			out.AuthorizationServers = []string{s.cfg.Auth.IssuerURL}
		}
		write(w, http.StatusOK, out)
	}
	mux.HandleFunc("GET "+protectedResourcePath, metadata)
	mux.HandleFunc("GET "+protectedResourcePath+"/mcp", metadata)
	tools := hephmcp.NewServer(remoteService{s}, nil)
	tools.AddReceivingMiddleware(remoteToolMiddleware)
	stream := sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return tools },
		&sdk.StreamableHTTPOptions{Stateless: true, JSONResponse: true})
	mux.HandleFunc("/mcp", func(w http.ResponseWriter, r *http.Request) {
		if s.auth != nil {
			pat, tenant, isPAT, err := s.authenticateAPIToken(r)
			if isPAT && err == nil {
				if !slices.Contains(pat.Scope, api.ScopeMCP) {
					writeError(w, http.StatusForbidden, "FORBIDDEN", "API token scope does not permit MCP")
					return
				}
				if err := tenantActive(tenant.Status); err != nil {
					respondError(w, r, err)
					return
				}
				s.serveMCP(w, r, stream, remoteCaller{user: s.user(tenant, nil), patTenant: &tenant})
				return
			}
			if user, _, err := s.auth.AuthenticateMCP(r); !isPAT && err == nil {
				s.serveMCP(w, r, stream, remoteCaller{user: user})
				return
			}
		}
		challenge := `Bearer realm="next-hephaestus-mcp"`
		if origin := s.mcpOrigin(r); origin != "" {
			challenge += ", resource_metadata=" + strconv.Quote(origin+protectedResourcePath+"/mcp")
		}
		w.Header().Set("WWW-Authenticate", challenge)
		writeError(w, http.StatusUnauthorized, "UNAUTHENTICATED", "valid bearer token required")
	})
}

func (s server) mcpOrigin(r *http.Request) string {
	u, err := url.Parse(auth.Origin(r, s.cfg.Web.PublicURL))
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" ||
		u.User != nil || u.Path != "" || u.ForceQuery || u.RawQuery != "" || u.Fragment != "" {
		return ""
	}
	return u.String()
}

func (s server) serveMCP(w http.ResponseWriter, r *http.Request, stream http.Handler, caller remoteCaller) {
	if r.Header.Get("Origin") != "" && !auth.SameOrigin(r, auth.Origin(r, s.cfg.Web.PublicURL)) {
		writeError(w, http.StatusForbidden, "FORBIDDEN", "cross-origin MCP request denied")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, int64(s.db.EffectiveSettings(r.Context(), s.cfg).Server.MaxPatchBytes)*6+(1<<20))
	caller.requestContext = r.Context()
	stream.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), remoteCallerKey{}, caller)))
}

type remoteCaller struct {
	user           api.UserInfo
	patTenant      *api.AdminTenantInfo
	requestContext context.Context
	gitToken       string
	gitUsername    string
}

func remoteToolMiddleware(next sdk.MethodHandler) sdk.MethodHandler {
	return func(ctx context.Context, method string, req sdk.Request) (result sdk.Result, err error) {
		call, ok := req.(*sdk.CallToolRequest)
		if !ok {
			result, err := next(ctx, method, req)
			caller, _ := ctx.Value(remoteCallerKey{}).(remoteCaller)
			if list, ok := result.(*sdk.ListToolsResult); ok && list != nil && caller.patTenant != nil {
				filtered := *list
				filtered.Tools = nil
				for _, tool := range list.Tools {
					if permitsTokenMCPTool(tool.Name) {
						filtered.Tools = append(filtered.Tools, tool)
					}
				}
				result = &filtered
			}
			return result, err
		}
		defer func() {
			if recovered := recover(); recovered != nil {
				slog.Error("MCP tool panicked", "tool", call.Params.Name, "panic_type", fmt.Sprintf("%T", recovered), "stack", string(debug.Stack()))
				result = &sdk.CallToolResult{IsError: true, Content: []sdk.Content{&sdk.TextContent{Text: "INTERNAL: request failed"}}}
				err = nil
			}
		}()
		caller, ok := ctx.Value(remoteCallerKey{}).(remoteCaller)
		if !ok {
			return nil, denied("UNAUTHENTICATED", "valid bearer token required")
		}
		if caller.patTenant != nil && !permitsTokenMCPTool(call.Params.Name) {
			return nil, denied("FORBIDDEN", "API token scope does not permit this tool")
		}
		if call.Extra != nil && (call.Params.Name == "submit_job" || call.Params.Name == "submit_workflow" || call.Params.Name == "create_devpod") {
			caller.gitToken = call.Extra.Header.Get("X-Heph-Git-Token")
			if caller.gitToken != "" {
				caller.gitUsername = call.Extra.Header.Get("X-Heph-Git-Username")
			}
		}
		return next(context.WithValue(ctx, remoteCallerKey{}, caller), method, req)
	}
}
