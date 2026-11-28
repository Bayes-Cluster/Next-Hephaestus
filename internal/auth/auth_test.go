package auth

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
)

func TestVerifierJWKS(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	var issuer string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			json.NewEncoder(w).Encode(map[string]any{"issuer": issuer, "jwks_uri": issuer + "/keys", "id_token_signing_alg_values_supported": []string{"RS256"}})
		case "/keys":
			json.NewEncoder(w).Encode(map[string]any{"keys": []any{map[string]any{"kty": "RSA", "kid": "test", "n": base64.RawURLEncoding.EncodeToString(key.N.Bytes()), "e": "AQAB"}}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	issuer = srv.URL
	v, err := NewVerifier(context.Background(), config.Auth{IssuerURL: issuer, Audience: "heph", UsernameClaim: "preferred_username", GroupsClaim: "groups"})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, user, aud string
		expiry          time.Time
		valid           bool
	}{
		{"valid", "Alice", "heph", time.Now().Add(time.Minute), true},
		{"expired", "Alice", "heph", time.Now().Add(-time.Minute), false},
		{"invalid username", "../bob", "heph", time.Now().Add(time.Minute), false},
		{"wrong audience", "alice", "other", time.Now().Add(time.Minute), false},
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
		})
	}
}
