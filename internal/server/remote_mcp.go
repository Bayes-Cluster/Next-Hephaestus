package server

import (
	"context"
	"net/http"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/auth"
	hephmcp "github.com/Bayes-Cluster/Next-Hephaestus/internal/mcp"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

type mcpIdentityKey struct{}

func (s server) registerRemoteMCP(mux *http.ServeMux) {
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
		w.Header().Set("WWW-Authenticate", `Bearer realm="next-hephaestus-mcp"`)
		writeError(w, http.StatusUnauthorized, "UNAUTHENTICATED", "valid bearer token required")
	})
}

func (s server) serveMCP(w http.ResponseWriter, r *http.Request, stream http.Handler, user api.UserInfo) {
	if r.Header.Get("Origin") != "" && !auth.SameOrigin(r, auth.Origin(r, s.cfg.Web.PublicURL)) {
		writeError(w, http.StatusForbidden, "FORBIDDEN", "cross-origin MCP request denied")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, int64(s.cfg.Server.MaxPatchBytes)*6+(1<<20))
	stream.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), mcpIdentityKey{}, user)))
}
