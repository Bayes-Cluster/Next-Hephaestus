package auth

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeIdP is a minimal OIDC provider: discovery, JWKS and a token endpoint,
// enough for Login and Refresh over real HTTP. A nil scopesSupported omits the
// field from discovery entirely.
type fakeIdP struct {
	mu                  sync.Mutex
	srv                 *httptest.Server
	key                 *rsa.PrivateKey
	scopesSupported     []string
	issueRefreshToken   bool
	rotateRefreshTokens bool
	currentRefreshToken string
	tokenScope          string
	refreshGrants       int
}

func newFakeIdP(t *testing.T, scopesSupported []string, issueRefreshToken bool) *fakeIdP {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeIdP{key: key, scopesSupported: scopesSupported, issueRefreshToken: issueRefreshToken}
	srv := httptest.NewServer(f)
	f.srv = srv
	t.Cleanup(srv.Close)
	return f
}

func (f *fakeIdP) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	switch r.URL.Path {
	case "/.well-known/openid-configuration":
		doc := map[string]any{
			"issuer":                                f.srv.URL,
			"authorization_endpoint":                f.srv.URL + "/authorize",
			"token_endpoint":                        f.srv.URL + "/token",
			"jwks_uri":                              f.srv.URL + "/keys",
			"id_token_signing_alg_values_supported": []string{"RS256"},
		}
		if f.scopesSupported != nil {
			doc["scopes_supported"] = f.scopesSupported
		}
		json.NewEncoder(w).Encode(doc)
	case "/keys":
		json.NewEncoder(w).Encode(map[string]any{"keys": []any{map[string]any{
			"kty": "RSA", "kid": "test", "n": base64.RawURLEncoding.EncodeToString(f.key.N.Bytes()), "e": "AQAB"}}})
	case "/token":
		if err := r.ParseForm(); err != nil {
			http.Error(w, "bad form", http.StatusBadRequest)
			return
		}
		refresh := r.Form.Get("grant_type") == "refresh_token"
		f.mu.Lock()
		if refresh {
			f.refreshGrants++
		} else {
			f.tokenScope = r.Form.Get("scope")
		}
		body, status := f.tokenResponse(refresh, r.Form.Get("refresh_token"))
		f.mu.Unlock()
		w.WriteHeader(status)
		w.Write(body)
	default:
		http.NotFound(w, r)
	}
}

func (f *fakeIdP) signIDToken() string {
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","kid":"test"}`))
	claims, _ := json.Marshal(map[string]any{
		"iss": f.srv.URL, "sub": "user-1", "aud": "heph-cli", "exp": time.Now().Add(5 * time.Minute).Unix(),
		"preferred_username": "alice", "groups": []string{"research"},
	})
	payload := header + "." + base64.RawURLEncoding.EncodeToString(claims)
	hash := sha256.Sum256([]byte(payload))
	sig, err := rsa.SignPKCS1v15(rand.Reader, f.key, crypto.SHA256, hash[:])
	if err != nil {
		return ""
	}
	return payload + "." + base64.RawURLEncoding.EncodeToString(sig)
}

// tokenResponse builds the token endpoint reply. With rotateRefreshTokens set,
// every grant issues a fresh refresh token and reuse of a revoked one is
// rejected with invalid_grant, like Authentik's token families.
func (f *fakeIdP) tokenResponse(refresh bool, presented string) ([]byte, int) {
	if refresh && f.rotateRefreshTokens && presented != f.currentRefreshToken {
		return []byte(`{"error":"invalid_grant"}`), http.StatusBadRequest
	}
	refreshToken := ""
	switch {
	case f.rotateRefreshTokens:
		f.currentRefreshToken = fmt.Sprintf("rt-%d", f.refreshGrants)
		refreshToken = f.currentRefreshToken
	case f.issueRefreshToken || refresh:
		refreshToken = "rt-issued"
	}
	return f.tokenJSON(refreshToken), http.StatusOK
}

func (f *fakeIdP) tokenJSON(refreshToken string) []byte {
	body := map[string]any{
		"access_token": "at-" + f.srv.URL, "token_type": "Bearer", "expires_in": 300,
		"scope": "openid profile email groups", "id_token": f.signIDToken(),
	}
	if refreshToken != "" {
		body["refresh_token"] = refreshToken
	}
	raw, _ := json.Marshal(body)
	return raw
}

func (f *fakeIdP) refreshGrantCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.refreshGrants
}

// callbackTarget returns the local callback URL and authorize query from an
// authorization URL produced by Login.
func callbackTarget(t *testing.T, authURL string) (string, url.Values) {
	t.Helper()
	u, err := url.Parse(authURL)
	if err != nil {
		t.Fatal(err)
	}
	ru, err := url.Parse(u.Query().Get("redirect_uri"))
	if err != nil {
		t.Fatal(err)
	}
	return ru.Scheme + "://" + ru.Host + "/callback", u.Query()
}

func hitCallback(t *testing.T, target string, q url.Values) {
	t.Helper()
	resp, err := http.Get(target + "?" + q.Encode())
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
}

func expire(creds *Credentials) {
	creds.Token.Expiry = time.Now().Add(-time.Minute)
	creds.IDExpiry = time.Now().Add(-time.Minute)
}

func TestLoginRequestsOfflineAccessWhenAdvertised(t *testing.T) {
	f := newFakeIdP(t, []string{"openid", "profile", "email", "groups", "offline_access"}, true)
	var authScope string
	creds, err := Login(context.Background(), "https://heph.example", f.srv.URL, "heph-cli", func(authURL string) {
		target, q := callbackTarget(t, authURL)
		authScope = q.Get("scope")
		q.Set("code", "auth-code")
		hitCallback(t, target, q)
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(authScope, "offline_access") {
		t.Fatalf("authorize scope = %q, want offline_access", authScope)
	}
	if creds.Token.RefreshToken == "" {
		t.Fatal("refresh token not stored")
	}
	expire(creds)
	changed, err := creds.Refresh(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !changed || !creds.Token.Valid() || !creds.IDExpiry.After(time.Now()) {
		t.Fatalf("refresh did not renew credentials: changed=%v", changed)
	}
	// Short-lived tokens inside the 5-minute refresh window are renewed on use.
	creds.Token.Expiry = time.Now().Add(2 * time.Minute)
	creds.IDExpiry = time.Now().Add(2 * time.Minute)
	if changed, err := creds.Refresh(context.Background()); err != nil || !changed {
		t.Fatalf("refresh window: changed=%v, err=%v, want proactive renewal", changed, err)
	}
	if n := f.refreshGrantCount(); n != 2 {
		t.Fatalf("refresh grants = %d, want 2", n)
	}
}

func TestLoginScopesUnchangedWithoutOfflineAccess(t *testing.T) {
	for _, supported := range [][]string{
		{"openid", "profile", "email", "groups"},
		nil, // discovery without scopes_supported
	} {
		f := newFakeIdP(t, supported, true) // refresh issued unconditionally, Gitea style
		var authScope string
		creds, err := Login(context.Background(), "https://heph.example", f.srv.URL, "heph-cli", func(authURL string) {
			target, q := callbackTarget(t, authURL)
			authScope = q.Get("scope")
			q.Set("code", "auth-code")
			hitCallback(t, target, q)
		})
		if err != nil {
			t.Fatal(err)
		}
		if authScope != "openid profile email groups" {
			t.Fatalf("authorize scope = %q, want unchanged default set", authScope)
		}
		if creds.Token.RefreshToken == "" {
			t.Fatal("refresh token not stored")
		}
	}
}

func TestLoginRetriesWithoutOfflineAccessOnInvalidScope(t *testing.T) {
	f := newFakeIdP(t, []string{"openid", "profile", "email", "groups", "offline_access"}, true)
	attempts := 0
	var scopes []string
	creds, err := Login(context.Background(), "https://heph.example", f.srv.URL, "heph-cli", func(authURL string) {
		target, q := callbackTarget(t, authURL)
		scopes = append(scopes, q.Get("scope"))
		attempts++
		if attempts == 1 {
			q.Set("error", "invalid_scope")
			q.Set("error_description", "offline_access is not allowed for this client")
		} else {
			q.Set("code", "auth-code")
		}
		hitCallback(t, target, q)
	})
	if err != nil {
		t.Fatal(err)
	}
	if attempts != 2 || !strings.Contains(scopes[0], "offline_access") || strings.Contains(scopes[1], "offline_access") {
		t.Fatalf("attempts = %d, scopes = %q", attempts, scopes)
	}
	if creds.Token.RefreshToken == "" {
		t.Fatal("refresh token not stored after retry")
	}
}

func TestLoginSurfacesProviderError(t *testing.T) {
	f := newFakeIdP(t, []string{"openid", "profile", "email", "groups", "offline_access"}, false)
	_, err := Login(context.Background(), "https://heph.example", f.srv.URL, "heph-cli", func(authURL string) {
		target, q := callbackTarget(t, authURL)
		q.Set("error", "access_denied")
		q.Set("error_description", "user denied the request")
		hitCallback(t, target, q)
	})
	if err == nil || err.Error() != "access_denied: user denied the request" {
		t.Fatalf("error = %v, want provider error passthrough", err)
	}
}

func TestLoginInvalidScopeRetryFailureSurfaces(t *testing.T) {
	f := newFakeIdP(t, []string{"openid", "profile", "email", "groups", "offline_access"}, false)
	attempts := 0
	_, err := Login(context.Background(), "https://heph.example", f.srv.URL, "heph-cli", func(authURL string) {
		target, q := callbackTarget(t, authURL)
		attempts++
		q.Set("error", "invalid_scope")
		q.Set("error_description", "scope not permitted")
		hitCallback(t, target, q)
	})
	if attempts != 2 {
		t.Fatalf("authorize attempts = %d, want 2", attempts)
	}
	if err == nil || err.Error() != "invalid_scope: scope not permitted" {
		t.Fatalf("error = %v, want retried invalid_scope passthrough", err)
	}
}

func TestRefreshKeepsValidCredentialsWhenRevoked(t *testing.T) {
	f := newFakeIdP(t, []string{"openid", "profile", "email", "groups", "offline_access"}, false)
	f.rotateRefreshTokens = true
	credsA := loginOK(t, f)
	credsB := *credsA // a second process holding the same stored credentials
	stored := credsA.Token.RefreshToken
	if changed, err := credsA.Refresh(context.Background()); err != nil || !changed {
		t.Fatalf("first refresh: changed=%v, err=%v", changed, err)
	}
	if credsA.Token.RefreshToken == stored {
		t.Fatal("refresh token did not rotate")
	}
	// B refreshes with the now-revoked token; its stored credentials are still
	// valid, so it must keep them instead of failing the command.
	changed, err := credsB.Refresh(context.Background())
	if err != nil || changed {
		t.Fatalf("revoked refresh: changed=%v, err=%v, want silent fallback", changed, err)
	}
	if credsB.Token.RefreshToken != stored || !credsB.Token.Valid() || !credsB.IDExpiry.After(time.Now()) {
		t.Fatalf("B did not keep its stored credentials")
	}
}

func TestRefreshExpiredCredentialsStillErrorWhenRevoked(t *testing.T) {
	f := newFakeIdP(t, []string{"openid", "profile", "email", "groups", "offline_access"}, false)
	f.rotateRefreshTokens = true
	creds := loginOK(t, f)
	other := *creds // a second process refreshes first, revoking the shared token
	if changed, err := other.Refresh(context.Background()); err != nil || !changed {
		t.Fatalf("first refresh: changed=%v, err=%v", changed, err)
	}
	expire(creds)
	if _, err := creds.Refresh(context.Background()); err == nil || !strings.Contains(err.Error(), "invalid_grant") {
		t.Fatalf("error = %v, want the provider's invalid_grant so re-login triggers", err)
	}
}

func loginOK(t *testing.T, f *fakeIdP) *Credentials {
	t.Helper()
	creds, err := Login(context.Background(), "https://heph.example", f.srv.URL, "heph-cli", func(authURL string) {
		target, q := callbackTarget(t, authURL)
		q.Set("code", "auth-code")
		hitCallback(t, target, q)
	})
	if err != nil {
		t.Fatal(err)
	}
	return creds
}

func TestRefreshWithoutRefreshTokenExplainsRenewal(t *testing.T) {
	f := newFakeIdP(t, nil, false) // no offline_access, no refresh token
	creds := loginOK(t, f)
	if !strings.Contains(creds.IDToken, ".") {
		t.Fatal("ID token not stored")
	}
	expire(creds)
	_, err := creds.Refresh(context.Background())
	if err == nil || !strings.Contains(err.Error(), "heph login") {
		t.Fatalf("error = %v, want guidance to re-login", err)
	}
}
