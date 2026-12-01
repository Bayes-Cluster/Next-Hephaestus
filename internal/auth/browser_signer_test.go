package auth

import (
	"strings"
	"testing"
)

func TestBrowserSigningKeyRotation(t *testing.T) {
	oldKey, newKey := strings.Repeat("a", 32), strings.Repeat("b", 32)
	token := NewSigner(oldKey).Seal("app-login", "grant")
	rotated := NewSigner(newKey, oldKey)
	var grant string
	if !rotated.Open("app-login", token, &grant) || grant != "grant" {
		t.Fatal("previous key should verify during rotation")
	}
	if rotated.Open("app-session", token, &grant) || NewSigner(newKey).Open("app-login", token, &grant) {
		t.Fatal("token verified with a different purpose or after key retirement")
	}
}
