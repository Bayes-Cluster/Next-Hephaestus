package auth

import (
	"context"
	"crypto/subtle"
	"errors"
	"net/http"
	"strings"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/heph-ie/hephaestus/internal/config"
	"github.com/heph-ie/hephaestus/pkg/api"
	"golang.org/x/oauth2"
)

// DefaultOAuthScopes keeps CLI and browser PKCE requests identical so providers
// such as Gitea do not reject a second flow for the same client with different scopes.
var DefaultOAuthScopes = []string{oidc.ScopeOpenID, "profile", "email", "groups"}

// oauthScopes extends DefaultOAuthScopes with offline_access when the provider
// discovery advertises it, so providers such as Authentik issue refresh tokens
// the CLI can renew credentials with. Providers that do not advertise it keep
// the default set unchanged. Both flows must request the same scopes.
func oauthScopes(provider *oidc.Provider) []string {
	var meta struct {
		ScopesSupported []string `json:"scopes_supported"`
	}
	if provider != nil && provider.Claims(&meta) == nil {
		for _, scope := range meta.ScopesSupported {
			if scope == "offline_access" {
				return append(append([]string(nil), DefaultOAuthScopes...), "offline_access")
			}
		}
	}
	return append([]string(nil), DefaultOAuthScopes...)
}

type Verifier struct {
	cfg      config.Auth
	scopes   []string
	oidc     *oidc.IDTokenVerifier
	browser  *oidc.IDTokenVerifier
	mcp      *oidc.IDTokenVerifier
	endpoint oauth2.Endpoint
}

func NewVerifier(ctx context.Context, cfg config.Auth) (*Verifier, error) {
	provider, err := oidc.NewProvider(ctx, cfg.IssuerURL)
	if err != nil {
		return nil, err
	}
	v := &Verifier{cfg: cfg, scopes: oauthScopes(provider), oidc: provider.Verifier(&oidc.Config{ClientID: cfg.Audience}),
		browser: provider.Verifier(&oidc.Config{ClientID: cfg.ClientID}), endpoint: provider.Endpoint()}
	v.mcp = v.oidc
	if cfg.MCPAudience != "" && cfg.MCPAudience != cfg.Audience {
		v.mcp = provider.Verifier(&oidc.Config{ClientID: cfg.MCPAudience})
	}
	return v, nil
}

// NewStaticVerifier is for explicitly configured offline development.
func NewStaticVerifier(cfg config.Auth) (*Verifier, error) {
	if len(cfg.DevStaticTokens) == 0 {
		return nil, errors.New("offline mode requires configured dev_static_tokens")
	}
	return &Verifier{cfg: cfg, scopes: append([]string(nil), DefaultOAuthScopes...)}, nil
}

func SanitizeUsername(raw string) (string, error) {
	for i := 0; i < len(raw); i++ {
		if raw[i] >= 128 {
			return "", errors.New("username must be an ASCII RFC 1123 label")
		}
	}
	name := strings.ToLower(raw)
	if len(name) > 61 || !config.IsLabel(name) {
		return "", errors.New("username must fit an RFC 1123 namespace suffix")
	}
	return name, nil
}

func (v *Verifier) Authenticate(r *http.Request) (api.UserInfo, string, error) {
	return v.authenticate(r, v.oidc, true)
}

func (v *Verifier) AuthenticateMCP(r *http.Request) (api.UserInfo, string, error) {
	return v.authenticate(r, v.mcp, v.oidc == nil)
}

func (v *Verifier) authenticate(r *http.Request, verifier *oidc.IDTokenVerifier, devTokens bool) (api.UserInfo, string, error) {
	bearer := bearerToken(r)
	if bearer == "" || strings.HasPrefix(bearer, APITokenPrefix) {
		return api.UserInfo{}, "", errors.New("invalid bearer token")
	}
	if devTokens {
		for token, username := range v.cfg.DevStaticTokens {
			if subtle.ConstantTimeCompare([]byte(token), []byte(bearer)) == 1 {
				name, err := SanitizeUsername(username)
				return api.UserInfo{Username: name, Groups: []string{}, Issuer: "heph:dev-static", Subject: name}, bearer, err
			}
		}
	}
	if verifier == nil {
		return api.UserInfo{}, "", errors.New("invalid bearer token")
	}
	token, err := verifier.Verify(r.Context(), bearer)
	if err != nil {
		return api.UserInfo{}, "", err
	}
	u, err := v.identity(token)
	return u, bearer, err
}

func bearerToken(r *http.Request) string {
	parts := strings.Fields(r.Header.Get("Authorization"))
	if len(parts) == 2 && strings.EqualFold(parts[0], "Bearer") {
		return parts[1]
	}
	return ""
}

func (v *Verifier) identity(token *oidc.IDToken) (api.UserInfo, error) {
	var claims map[string]any
	if err := token.Claims(&claims); err != nil {
		return api.UserInfo{}, err
	}
	raw, _ := claims[v.cfg.UsernameClaim].(string)
	name, err := SanitizeUsername(raw)
	if err != nil {
		return api.UserInfo{}, err
	}
	groups := []string{}
	if value, exists := claims[v.cfg.GroupsClaim]; exists && value != nil {
		list, ok := value.([]any)
		if !ok {
			return api.UserInfo{}, errors.New("invalid groups claim")
		}
		for _, value := range list {
			group, ok := value.(string)
			if !ok {
				return api.UserInfo{}, errors.New("invalid group in groups claim")
			}
			groups = append(groups, group)
		}
	}
	email, _ := claims["email"].(string)
	verified, _ := claims["email_verified"].(bool)
	if token.Subject == "" {
		return api.UserInfo{}, errors.New("missing OIDC subject")
	}
	return api.UserInfo{Username: name, Groups: groups, Issuer: token.Issuer, Subject: token.Subject, Email: email, EmailVerified: verified}, nil
}
