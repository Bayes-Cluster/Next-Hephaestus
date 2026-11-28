package auth

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
)

const SessionCookie = "heph_session"
const AppCookie = "heph_app_token"
const LoginCookie = "heph_login"

type Signer struct{ key []byte }

func NewSigner(key string) *Signer {
	if key != "" {
		return &Signer{key: []byte(key)}
	}
	var secret [32]byte
	rand.Read(secret[:])
	return &Signer{key: secret[:]}
}

func (s *Signer) mac(purpose, body string) []byte {
	m := hmac.New(sha256.New, s.key)
	m.Write([]byte(purpose + "." + body))
	return m.Sum(nil)
}

func (s *Signer) Seal(purpose string, value any) string {
	data, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	body := base64.RawURLEncoding.EncodeToString(data)
	return body + "." + base64.RawURLEncoding.EncodeToString(s.mac(purpose, body))
}

func (s *Signer) Open(purpose, value string, out any) bool {
	body, signature, ok := strings.Cut(value, ".")
	if !ok {
		return false
	}
	sig, err := base64.RawURLEncoding.DecodeString(signature)
	if err != nil || !hmac.Equal(sig, s.mac(purpose, body)) {
		return false
	}
	data, err := base64.RawURLEncoding.DecodeString(body)
	return err == nil && json.Unmarshal(data, out) == nil
}

type LoginState struct {
	State    string
	Verifier string
	Nonce    string
	Next     string
	Expires  int64
}

func RelativePath(value string) (string, bool) {
	if len(value) > 2048 || !strings.HasPrefix(value, "/") || strings.HasPrefix(value, "//") ||
		strings.ContainsAny(value, "\\\r\n\t") {
		return "", false
	}
	u, err := url.Parse(value)
	if err != nil || u.IsAbs() || u.Host != "" || u.Opaque != "" || strings.HasPrefix(u.Path, "//") || strings.ContainsAny(u.Path, "\\\r\n\t") {
		return "", false
	}
	for _, part := range strings.Split(u.Path, "/") {
		if part == "." || part == ".." {
			return "", false
		}
	}
	return u.String(), true
}

func (v *Verifier) oauth(origin string) oauth2.Config {
	return oauth2.Config{ClientID: v.cfg.ClientID, ClientSecret: v.cfg.ClientSecret, Endpoint: v.endpoint,
		RedirectURL: origin + "/auth/callback", Scopes: append([]string(nil), DefaultOAuthScopes...)}
}

func (v *Verifier) Login(origin, next string) (LoginState, string, error) {
	if v.browser == nil {
		return LoginState{}, "", errors.New("OIDC login is unavailable")
	}
	state := LoginState{State: oauth2.GenerateVerifier(), Verifier: oauth2.GenerateVerifier(), Nonce: oauth2.GenerateVerifier(),
		Next: next, Expires: time.Now().Add(5 * time.Minute).Unix()}
	cfg := v.oauth(origin)
	return state, cfg.AuthCodeURL(state.State, oauth2.S256ChallengeOption(state.Verifier), oidc.Nonce(state.Nonce)), nil
}

func (v *Verifier) Exchange(ctx context.Context, origin, code string, state LoginState) (api.UserInfo, error) {
	if v.browser == nil {
		return api.UserInfo{}, errors.New("OIDC login is unavailable")
	}
	cfg := v.oauth(origin)
	token, err := cfg.Exchange(ctx, code, oauth2.VerifierOption(state.Verifier))
	if err != nil {
		return api.UserInfo{}, err
	}
	raw, _ := token.Extra("id_token").(string)
	id, err := v.browser.Verify(ctx, raw)
	if err != nil {
		return api.UserInfo{}, err
	}
	if id.Nonce != state.Nonce {
		return api.UserInfo{}, errors.New("OIDC nonce mismatch")
	}
	return v.identity(id)
}

func Origin(r *http.Request, configured string) string {
	if configured != "" {
		return strings.TrimSuffix(configured, "/")
	}
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	return scheme + "://" + r.Host
}

func SameOrigin(r *http.Request, origin string) bool {
	site := r.Header.Get("Sec-Fetch-Site")
	if site != "" && site != "same-origin" {
		return false
	}
	if o := r.Header.Get("Origin"); o != "" {
		return strings.EqualFold(o, origin)
	}
	if ref := r.Referer(); ref != "" {
		u, err := url.Parse(ref)
		return err == nil && u.User == nil && strings.EqualFold(u.Scheme+"://"+u.Host, origin)
	}
	return site == "same-origin"
}

func Cookie(w http.ResponseWriter, name, value, path, domain string, secure bool, maxAge int) {
	http.SetCookie(w, &http.Cookie{Name: name, Value: value, Path: path, Domain: domain, HttpOnly: true,
		SameSite: http.SameSiteLaxMode, Secure: secure, MaxAge: maxAge})
}
