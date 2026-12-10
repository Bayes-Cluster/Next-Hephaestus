package auth

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/heph-ie/hephaestus/internal/config"
)

func TestVerifierJWKS(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	const issuer = "https://issuer.example"
	provider := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			json.NewEncoder(w).Encode(map[string]any{"issuer": issuer, "jwks_uri": issuer + "/keys", "id_token_signing_alg_values_supported": []string{"RS256"}})
		case "/keys":
			json.NewEncoder(w).Encode(map[string]any{"keys": []any{map[string]any{"kty": "RSA", "kid": "test", "n": base64.RawURLEncoding.EncodeToString(key.N.Bytes()), "e": "AQAB"}}})
		default:
			http.NotFound(w, r)
		}
	})
	ctx := oidc.ClientContext(t.Context(), &http.Client{Transport: oidcFixtureTransport{provider}})
	cfg := config.Auth{IssuerURL: issuer, Audience: "heph", UsernameClaim: "preferred_username", GroupsClaim: "groups"}
	v, err := NewVerifier(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	cfg.MCPAudience = "heph-mcp"
	scoped, err := NewVerifier(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, user, aud string
		expiry          time.Time
		valid, mcpValid bool
	}{
		{"API audience", "Alice", "heph", time.Now().Add(time.Minute), true, false},
		{"dedicated MCP audience", "Alice", "heph-mcp", time.Now().Add(time.Minute), false, true},
		{"expired API token", "Alice", "heph", time.Now().Add(-time.Minute), false, false},
		{"expired MCP token", "Alice", "heph-mcp", time.Now().Add(-time.Minute), false, false},
		{"invalid username", "../bob", "heph", time.Now().Add(time.Minute), false, false},
		{"wrong audience", "alice", "other", time.Now().Add(time.Minute), false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","kid":"test"}`))
			claims, _ := json.Marshal(map[string]any{"iss": issuer, "sub": "123", "aud": tc.aud, "exp": tc.expiry.Unix(), "preferred_username": tc.user, "groups": []string{"research"}})
			payload := header + "." + base64.RawURLEncoding.EncodeToString(claims)
			hash := sha256.Sum256([]byte(payload))
			signature, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, hash[:])
			if err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			req.Header.Set("Authorization", "Bearer "+payload+"."+base64.RawURLEncoding.EncodeToString(signature))
			user, _, err := v.Authenticate(req)
			if tc.valid {
				if err != nil || user.Username != "alice" || len(user.Groups) != 1 || user.Groups[0] != "research" {
					t.Fatalf("identity = %+v, %v", user, err)
				}
			} else if err == nil {
				t.Fatal("accepted invalid token")
			}
			if _, _, err := v.AuthenticateMCP(req); (err == nil) != tc.valid {
				t.Errorf("default MCP audience validation: %v", err)
			}
			if _, _, err := scoped.AuthenticateMCP(req); (err == nil) != tc.mcpValid {
				t.Errorf("dedicated MCP audience validation: %v", err)
			}
			if _, _, err := scoped.Authenticate(req); (err == nil) != tc.valid {
				t.Errorf("API audience validation with dedicated MCP audience: %v", err)
			}
		})
	}
}

type oidcFixtureTransport struct {
	handler http.Handler
}

func (t oidcFixtureTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	w := httptest.NewRecorder()
	t.handler.ServeHTTP(w, r)
	return w.Result(), nil
}

func TestNewVerifierScopesFollowDiscovery(t *testing.T) {
	for _, tc := range []struct {
		name            string
		offlineAccess   bool
		scopesSupported bool
	}{
		{"advertises offline_access", true, true},
		{"lists scopes without offline_access", false, true},
		{"no scopes_supported", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const issuer = "https://issuer.example"
			doc := map[string]any{"issuer": issuer}
			if tc.scopesSupported {
				supported := []string{"openid", "profile", "email", "groups"}
				if tc.offlineAccess {
					supported = append(supported, "offline_access")
				}
				doc["scopes_supported"] = supported
			}
			provider := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				json.NewEncoder(w).Encode(doc)
			})
			ctx := oidc.ClientContext(t.Context(), &http.Client{Transport: oidcFixtureTransport{provider}})
			v, err := NewVerifier(ctx, config.Auth{IssuerURL: issuer, Audience: "heph", UsernameClaim: "preferred_username", GroupsClaim: "groups"})
			if err != nil {
				t.Fatal(err)
			}
			want := append([]string(nil), DefaultOAuthScopes...)
			if tc.offlineAccess {
				want = append(want, "offline_access")
			}
			if !slices.Equal(v.scopes, want) {
				t.Fatalf("scopes = %q, want %q", v.scopes, want)
			}
		})
	}
}

// TestBrowserLoginAuthorizeScopeFollowsDiscovery drives the browser Login path
// and checks the /authorize scope parameter, guarding the invariant that CLI
// and browser flows request identical scopes.
func TestBrowserLoginAuthorizeScopeFollowsDiscovery(t *testing.T) {
	for _, tc := range []struct {
		name          string
		offlineAccess bool
	}{
		{"advertises offline_access", true},
		{"without offline_access", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const issuer = "https://issuer.example"
			doc := map[string]any{"issuer": issuer}
			if tc.offlineAccess {
				doc["scopes_supported"] = []string{"openid", "profile", "email", "groups", "offline_access"}
			}
			provider := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				json.NewEncoder(w).Encode(doc)
			})
			ctx := oidc.ClientContext(t.Context(), &http.Client{Transport: oidcFixtureTransport{provider}})
			v, err := NewVerifier(ctx, config.Auth{IssuerURL: issuer, ClientID: "browser", Audience: "heph", UsernameClaim: "preferred_username", GroupsClaim: "groups"})
			if err != nil {
				t.Fatal(err)
			}
			_, authorizeURL, err := v.Login("https://console.example.com", "/workloads")
			if err != nil {
				t.Fatal(err)
			}
			u, err := url.Parse(authorizeURL)
			if err != nil {
				t.Fatal(err)
			}
			scope := u.Query().Get("scope")
			if strings.Contains(scope, "offline_access") != tc.offlineAccess {
				t.Fatalf("authorize scope = %q, offline_access present = %v, want %v", scope, strings.Contains(scope, "offline_access"), tc.offlineAccess)
			}
		})
	}
}

func TestCredentialsPathXDG(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", "/tmp/custom-xdg")
	got, err := CredentialsPath()
	if err != nil {
		t.Fatalf("CredentialsPath() error = %v", err)
	}
	want := filepath.Join("/tmp/custom-xdg", "hephaestus", "credentials.json")
	if got != want {
		t.Fatalf("CredentialsPath() = %q, want %q", got, want)
	}

	t.Setenv("XDG_CONFIG_HOME", "")
	gotDefault, err := CredentialsPath()
	if err != nil {
		t.Fatalf("CredentialsPath() default error = %v", err)
	}
	if !filepath.IsAbs(gotDefault) || filepath.Base(gotDefault) != "credentials.json" {
		t.Fatalf("unexpected default credentials path %q", gotDefault)
	}
}
