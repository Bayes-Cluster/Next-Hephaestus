package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
)

// APITokenPrefix opens every API token, so that a token found in a log or a repository can be
// recognized and told from other credentials.
const APITokenPrefix = "heph_"

// apiTokenEntropy is the random content of an API token, in bytes.
const apiTokenEntropy = 32

// NewAPIToken returns an API token with 256 bits of entropy, and the hash that is stored for it.
func NewAPIToken() (token, hash string, err error) {
	var entropy [apiTokenEntropy]byte
	if _, err = rand.Read(entropy[:]); err != nil {
		return "", "", err
	}
	token = APITokenPrefix + base64.RawURLEncoding.EncodeToString(entropy[:])
	return token, APITokenHash(token), nil
}

// APITokenHash is the form an API token is stored in.
func APITokenHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}
