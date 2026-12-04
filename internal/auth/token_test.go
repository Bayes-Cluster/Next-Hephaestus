package auth

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"strings"
	"testing"
)

func TestNewAPIToken(t *testing.T) {
	token, hash, err := NewAPIToken()
	if err != nil {
		t.Fatal(err)
	}
	// A token is 256 random bits under a prefix that marks it, and is stored by the SHA-256
	// of its whole text.
	if !strings.HasPrefix(token, APITokenPrefix) || len(token) != len(APITokenPrefix)+base64.RawURLEncoding.EncodedLen(apiTokenEntropy) {
		t.Fatalf("token %q", token)
	}
	if sum := sha256.Sum256([]byte(token)); hex.EncodeToString(sum[:]) != hash {
		t.Fatalf("hash %q does not belong to the token", hash)
	}
	seen := map[string]bool{token: true}
	for range 1000 {
		token, _, err := NewAPIToken()
		if err != nil {
			t.Fatal(err)
		}
		if seen[token] {
			t.Fatalf("token %q was issued twice", token)
		}
		seen[token] = true
	}
}
