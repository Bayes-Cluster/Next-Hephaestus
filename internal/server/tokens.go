package server

import (
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/auth"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
)

func (s server) registerTokens(mux *routes) {
	protect := func(level access, next handler) http.HandlerFunc {
		return s.protect(level, func(w http.ResponseWriter, r *http.Request, u api.UserInfo, token string) error {
			if s.db == nil {
				return denied("UNAVAILABLE", "persistent storage is unavailable")
			}
			err := next(w, r, u, token)
			if errors.Is(err, sql.ErrNoRows) {
				return denied("NOT_FOUND", "token not found")
			}
			return err
		})
	}
	mux.HandleFunc("GET /api/v1/tokens", protect(accessActiveNoEnsure, s.listTokens))
	mux.HandleFunc("POST /api/v1/tokens", protect(accessActiveNoEnsure, s.createToken))
	mux.HandleFunc("DELETE /api/v1/tokens/{id}", protect(accessActiveNoEnsure, s.revokeToken))
}

// listTokens returns the caller's live tokens. A record carries no part of the token itself.
func (s server) listTokens(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	tokens, err := s.db.APITokens(r.Context(), u.TenantID)
	return storageResult(w, http.StatusOK, tokens, err)
}

// createToken issues an API token. The response carries the token this once, and the store
// keeps only its hash.
func (s server) createToken(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	var req api.CreateAPITokenRequest
	if err := readRequest(w, r, 4<<10, &req); err != nil {
		return err
	}
	if err := validTokenRequest(&req); err != nil {
		return err
	}
	token, hash, err := auth.NewAPIToken()
	if err != nil {
		return err
	}
	created, err := s.db.CreateAPIToken(r.Context(), api.APIToken{TenantID: u.TenantID, Name: req.Name, Scope: req.Scope,
		ExpiresAt: time.Now().Add(time.Duration(req.ExpiresIn) * time.Second)}, hash, u.Username)
	if err != nil {
		return err
	}
	w.Header().Set("Cache-Control", "no-store")
	write(w, http.StatusCreated, api.CreatedAPIToken{APIToken: created, Token: token})
	return nil
}

func (s server) revokeToken(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	return storageResult(w, http.StatusNoContent, nil, s.db.RevokeAPIToken(r.Context(), u.TenantID, r.PathValue("id"), u.Username))
}

// validTokenRequest checks the name, the scope and the lifetime of a token to be issued.
func validTokenRequest(req *api.CreateAPITokenRequest) error {
	req.Name = strings.TrimSpace(req.Name)
	// A NUL is refused like any other invalid input: PostgreSQL cannot store it in text.
	if req.Name == "" || utf8.RuneCountInString(req.Name) > 80 || strings.ContainsRune(req.Name, 0) {
		return invalid("name must have 1 to 80 characters")
	}
	if len(req.Scope) == 0 {
		return invalid("scope must name rest, read:rest and mcp, each at most once")
	}
	for i, scope := range req.Scope {
		if !slices.Contains(api.APITokenScopes, scope) || slices.Contains(req.Scope[:i], scope) {
			return invalid("scope must name rest, read:rest and mcp, each at most once")
		}
	}
	// The lifetime is compared as a number of seconds: converting a larger one to a duration
	// could wrap around into the allowed range.
	if req.ExpiresIn < api.MinAPITokenLifetimeSeconds || req.ExpiresIn > api.MaxAPITokenLifetimeSeconds {
		return invalid(fmt.Sprintf("expires_in must be between %d and %d seconds", api.MinAPITokenLifetimeSeconds, api.MaxAPITokenLifetimeSeconds))
	}
	return nil
}
