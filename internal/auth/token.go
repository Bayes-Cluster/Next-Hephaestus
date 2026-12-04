package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net/http"
	"strings"

	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
)

// AuthenticateAPIToken resolves a PAT on each request. The boolean identifies PAT
// credentials even when lookup fails, so callers cannot fall back to another identity.
func (v *Verifier) AuthenticateAPIToken(r *http.Request, lookup func(context.Context, string) (api.APIToken, error)) (api.APIToken, bool, error) {
	bearer := bearerToken(r)
	if !strings.HasPrefix(bearer, APITokenPrefix) {
		return api.APIToken{}, false, nil
	}
	if lookup == nil {
		return api.APIToken{}, true, errors.New("API token verification unavailable")
	}
	token, err := lookup(r.Context(), APITokenHash(bearer))
	return token, true, err
}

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
