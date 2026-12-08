package server

import (
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
)

func (s server) registerGitCredentials(mux *routes) {
	mux.HandleFunc("GET /api/v1/git-credentials", s.protect(accessActive, s.listGitCredentials))
	mux.HandleFunc("POST /api/v1/git-credentials", s.protect(accessActive, s.addGitCredential))
	mux.HandleFunc("DELETE /api/v1/git-credentials/{host}", s.protect(accessActive, s.deleteGitCredential))
}

func (s server) listGitCredentials(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	if err := s.requireDataStore(u); err != nil {
		return err
	}
	out, err := s.db.GitCredentials(r.Context(), u.TenantID)
	return storageResult(w, http.StatusOK, out, err)
}

// addGitCredential binds one external Git host to a vault secret carrying its `username` and
// `token` keys. Only the names are stored: the plaintext never leaves the vault, and clone
// credentials are minted from it at admission time.
func (s server) addGitCredential(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	if err := s.requireDataStore(u); err != nil {
		return err
	}
	var req api.GitCredentialBinding
	if err := readRequest(w, r, 16<<10, &req); err != nil {
		return err
	}
	settings := s.db.EffectiveSettings(r.Context(), s.cfg)
	host, err := bindableGitHost(&settings, req.Host)
	if err != nil {
		return err
	}
	if !config.IsLabel(req.SecretName) {
		return invalid("invalid secret name")
	}
	if err := s.jobs.Storage.ValidateGitCredentialSecret(r.Context(), u.Namespace, req.SecretName); err != nil {
		return err
	}
	created, err := s.db.AddGitCredential(r.Context(), u.TenantID, api.GitCredentialBinding{Host: host, SecretName: req.SecretName})
	if err != nil {
		return err
	}
	if !created {
		return denied("ALREADY_EXISTS", fmt.Sprintf("Git host %q is already bound", host))
	}
	out, err := s.db.GitCredential(r.Context(), u.TenantID, host)
	return storageResult(w, http.StatusCreated, out, err)
}

func (s server) deleteGitCredential(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	if err := s.requireDataStore(u); err != nil {
		return err
	}
	deleted, err := s.db.DeleteGitCredential(r.Context(), u.TenantID, strings.ToLower(r.PathValue("host")))
	if err == nil && !deleted {
		err = denied("NOT_FOUND", "Git credential binding unavailable")
	}
	return storageResult(w, http.StatusNoContent, nil, err)
}

// bindableGitHost validates a Git host for a credential binding: a bare lowercase hostname the
// platform allows cloning from and that is not the platform's own managed Git, which keeps its
// login-token routing.
func bindableGitHost(settings *config.Config, host string) (string, error) {
	host = strings.ToLower(strings.TrimSpace(host))
	if !config.IsName(host) || strings.ContainsAny(host, "/\\:@?#") {
		return "", invalid("host must be a bare hostname without scheme, port or path")
	}
	if !slices.Contains(settings.Git.AllowedHosts, host) {
		return "", invalid("host is not in git.allowed_hosts")
	}
	for _, managed := range managedGitHosts(settings) {
		if host == managed {
			return "", invalid("the platform Git host keeps its own credential routing")
		}
	}
	return host, nil
}

// managedGitHosts names the hostnames the platform serves Git on itself.
func managedGitHosts(cfg *config.Config) []string {
	var hosts []string
	for _, raw := range []string{cfg.Directory.Gitea.PublicURL, cfg.Auth.IssuerURL, cfg.Git.InternalCloneURL} {
		if raw == "" {
			continue
		}
		if u, err := url.Parse(raw); err == nil && u.Hostname() != "" {
			hosts = append(hosts, strings.ToLower(u.Hostname()))
		}
	}
	return hosts
}
