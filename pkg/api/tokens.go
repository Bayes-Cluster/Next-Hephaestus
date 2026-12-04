package api

import "time"

// Scopes of an API token. `rest` covers allowed REST operations, `read:rest`
// the read subset, and `mcp` the allowed remote MCP tools.
const (
	ScopeREST     = "rest"
	ScopeReadREST = "read:rest"
	ScopeMCP      = "mcp"
)

// APITokenScopes lists every scope an API token can carry.
var APITokenScopes = []string{ScopeREST, ScopeReadREST, ScopeMCP}

// Bounds of an API token's lifetime, in seconds.
const (
	MinAPITokenLifetimeSeconds = 60
	MaxAPITokenLifetimeSeconds = 365 * 24 * 60 * 60
)

type CreateAPITokenRequest struct {
	Name      string   `json:"name"`
	Scope     []string `json:"scope"`
	ExpiresIn int64    `json:"expires_in"`
}

// APIToken is the record of one API token. The token itself is returned by the request that
// creates it alone; the database keeps only its hash.
type APIToken struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Scope     []string  `json:"scope"`
	ExpiresAt time.Time `json:"expires_at"`
	CreatedAt time.Time `json:"created_at"`
	TenantID  string    `json:"-"`
}

// CreatedAPIToken answers a creation with the record and the token, which is shown this once.
type CreatedAPIToken struct {
	APIToken
	Token string `json:"token"`
}
