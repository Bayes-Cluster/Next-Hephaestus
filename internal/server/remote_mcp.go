package server

import (
	"context"
	"net/http"
	"net/url"
	"strconv"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/auth"
	hephmcp "github.com/Bayes-Cluster/Next-Hephaestus/internal/mcp"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	"github.com/go-chi/chi/v5"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

type mcpIdentityKey struct{}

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
	tools := hephmcp.NewRemoteServer(mux)
	stream := sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return tools },
		&sdk.StreamableHTTPOptions{Stateless: true, JSONResponse: true})
	mux.HandleFunc("/mcp", func(w http.ResponseWriter, r *http.Request) {
		if s.auth != nil {
			if user, _, err := s.auth.AuthenticateMCP(r); err == nil {
				s.serveMCP(w, r, stream, user)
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

func (s server) serveMCP(w http.ResponseWriter, r *http.Request, stream http.Handler, user api.UserInfo) {
	if r.Header.Get("Origin") != "" && !auth.SameOrigin(r, auth.Origin(r, s.cfg.Web.PublicURL)) {
		writeError(w, http.StatusForbidden, "FORBIDDEN", "cross-origin MCP request denied")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, int64(s.db.EffectiveSettings(r.Context(), s.cfg).Server.MaxPatchBytes)*6+(1<<20))
	// MCP tools dispatch independent API requests using this context.
	ctx := context.WithValue(r.Context(), chi.RouteCtxKey, (*chi.Context)(nil))
	stream.ServeHTTP(w, r.WithContext(context.WithValue(ctx, mcpIdentityKey{}, user)))
}
