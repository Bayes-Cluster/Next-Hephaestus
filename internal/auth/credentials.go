package auth

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
)

type Credentials struct {
	Server   string        `json:"server"`
	Issuer   string        `json:"issuer"`
	ClientID string        `json:"client_id"`
	Token    *oauth2.Token `json:"token"`
	IDToken  string        `json:"id_token"`
	IDExpiry time.Time     `json:"id_expiry"`
}

func CredentialsPath() (string, error) {
	if xdg := strings.TrimSpace(os.Getenv("XDG_CONFIG_HOME")); xdg != "" {
		return filepath.Join(xdg, "next-hephaestus", "credentials.json"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".config", "next-hephaestus", "credentials.json"), nil
}

func LoadCredentials(path string) (*Credentials, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	stat, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !stat.Mode().IsRegular() || stat.Mode().Perm() != 0600 {
		return nil, errors.New("credentials file must be a regular file with permissions 0600")
	}
	var c Credentials
	if err := json.NewDecoder(f).Decode(&c); err != nil {
		return nil, err
	}
	if c.Token == nil || c.IDToken == "" || c.Server == "" || c.Issuer == "" || c.ClientID == "" {
		return nil, errors.New("incomplete credentials")
	}
	return &c, nil
}

func (c *Credentials) Save(path string) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".credentials-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err := json.NewEncoder(f).Encode(c); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

func oauthConfig(ctx context.Context, issuer, clientID string) (*oidc.Provider, *oauth2.Config, error) {
	provider, err := oidc.NewProvider(ctx, issuer)
	if err != nil {
		return nil, nil, err
	}
	endpoint := provider.Endpoint()
	endpoint.AuthStyle = oauth2.AuthStyleInParams
	return provider, &oauth2.Config{ClientID: clientID, Endpoint: endpoint, Scopes: append([]string(nil), DefaultOAuthScopes...)}, nil
}

func Login(ctx context.Context, serverURL, issuer, clientID string, openURL func(string)) (*Credentials, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	provider, cfg, err := oauthConfig(ctx, issuer, clientID)
	if err != nil {
		return nil, err
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	cfg.RedirectURL = "http://" + listener.Addr().String() + "/callback"
	stateBytes := make([]byte, 32)
	if _, err := rand.Read(stateBytes); err != nil {
		listener.Close()
		return nil, err
	}
	state := base64.RawURLEncoding.EncodeToString(stateBytes)
	verifier := oauth2.GenerateVerifier()
	type callback struct {
		code string
		err  error
	}
	result := make(chan callback, 1)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /callback", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("state") != state {
			http.Error(w, "Invalid OAuth state", http.StatusBadRequest)
			return
		}
		out := callback{code: q.Get("code")}
		if out.code == "" || q.Get("error") != "" {
			out.err = errors.New("OAuth authorization was denied")
		}
		select {
		case result <- out:
		default:
		}
		fmt.Fprintln(w, "You can return to heph.")
	})
	httpServer := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	defer httpServer.Close()
	serveErr := make(chan error, 1)
	go func() { serveErr <- httpServer.Serve(listener) }()
	openURL(cfg.AuthCodeURL(state, oauth2.S256ChallengeOption(verifier)))
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case err := <-serveErr:
		return nil, err
	case out := <-result:
		if out.err != nil {
			return nil, out.err
		}
		token, err := cfg.Exchange(ctx, out.code, oauth2.VerifierOption(verifier))
		if err != nil {
			return nil, err
		}
		c := &Credentials{Server: strings.TrimRight(serverURL, "/"), Issuer: issuer, ClientID: clientID}
		if err := c.updateToken(ctx, provider, token); err != nil {
			return nil, err
		}
		return c, nil
	}
}

func (c *Credentials) Refresh(ctx context.Context) (bool, error) {
	refreshAfter := time.Now().Add(30 * time.Second)
	if c.Token.Valid() && (c.Token.Expiry.IsZero() || c.Token.Expiry.After(refreshAfter)) && c.IDExpiry.After(refreshAfter) {
		return false, nil
	}
	if c.Token.RefreshToken == "" && c.Token.Valid() && c.IDExpiry.After(time.Now()) {
		return false, nil
	}
	provider, cfg, err := oauthConfig(ctx, c.Issuer, c.ClientID)
	if err != nil {
		return false, err
	}
	expired := *c.Token
	expired.Expiry = time.Now().Add(-time.Hour)
	token, err := cfg.TokenSource(ctx, &expired).Token()
	if err != nil {
		return false, err
	}
	if err := c.updateToken(ctx, provider, token); err != nil {
		return false, err
	}
	return true, nil
}

func (c *Credentials) updateToken(ctx context.Context, provider *oidc.Provider, token *oauth2.Token) error {
	if raw, _ := token.Extra("id_token").(string); raw != "" {
		id, err := provider.Verifier(&oidc.Config{ClientID: c.ClientID}).Verify(ctx, raw)
		if err != nil {
			return err
		}
		c.IDToken, c.IDExpiry = raw, id.Expiry
	}
	if c.IDToken == "" || !c.IDExpiry.After(time.Now()) {
		return errors.New("OIDC provider did not return a current ID token")
	}
	c.Token = token
	return nil
}
