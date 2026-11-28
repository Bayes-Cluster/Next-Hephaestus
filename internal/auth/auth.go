package auth

import (
	"context"
	"crypto/subtle"
	"errors"
	"net/http"
	"strings"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	"github.com/coreos/go-oidc/v3/oidc"
)

type Verifier struct {
	cfg  config.Auth
	oidc *oidc.IDTokenVerifier
}

func NewVerifier(ctx context.Context, cfg config.Auth) (*Verifier, error) {
	provider, err := oidc.NewProvider(ctx, cfg.IssuerURL)
	if err != nil {
		return nil, err
	}
	return &Verifier{cfg: cfg, oidc: provider.Verifier(&oidc.Config{ClientID: cfg.Audience})}, nil
}

// NewStaticVerifier is for explicitly configured offline development.
func NewStaticVerifier(cfg config.Auth) (*Verifier, error) {
	if len(cfg.DevStaticTokens) == 0 {
		return nil, errors.New("offline mode requires configured dev_static_tokens")
	}
	return &Verifier{cfg: cfg}, nil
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
	parts := strings.Fields(r.Header.Get("Authorization"))
	if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") {
		return api.UserInfo{}, "", errors.New("missing bearer token")
	}
	bearer := parts[1]
	for token, username := range v.cfg.DevStaticTokens {
		if subtle.ConstantTimeCompare([]byte(token), []byte(bearer)) == 1 {
			name, err := SanitizeUsername(username)
			return api.UserInfo{Username: name, Groups: []string{}}, bearer, err
		}
	}
	if v.oidc == nil {
		return api.UserInfo{}, "", errors.New("invalid bearer token")
	}
	token, err := v.oidc.Verify(r.Context(), bearer)
	if err != nil {
		return api.UserInfo{}, "", err
	}
	var claims map[string]any
	if err := token.Claims(&claims); err != nil {
		return api.UserInfo{}, "", err
	}
	raw, _ := claims[v.cfg.UsernameClaim].(string)
	name, err := SanitizeUsername(raw)
	if err != nil {
		return api.UserInfo{}, "", err
	}
	groups := []string{}
	if value, exists := claims[v.cfg.GroupsClaim]; exists && value != nil {
		list, ok := value.([]any)
		if !ok {
			return api.UserInfo{}, "", errors.New("invalid groups claim")
		}
		for _, value := range list {
			group, ok := value.(string)
			if !ok {
				return api.UserInfo{}, "", errors.New("invalid group in groups claim")
			}
			groups = append(groups, group)
		}
	}
	return api.UserInfo{Username: name, Groups: groups}, bearer, nil
}
