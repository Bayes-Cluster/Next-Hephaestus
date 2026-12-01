package k8s

import (
	"net/url"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
)

func (m *Manager) gitCloneInput(settings *config.Config, git api.GitContext, token string) (api.GitContext, string, error) {
	repo, err := url.Parse(git.RepoURL)
	if err != nil || repo.Hostname() == "" || (repo.Scheme != "https" && repo.Scheme != "http") || gitPort(repo) == 0 ||
		repo.User != nil || repo.ForceQuery || repo.RawQuery != "" || strings.Contains(git.RepoURL, "#") || !validRepoPath(repo) {
		return api.GitContext{}, "", invalid("git.repo_url must be an HTTP(S) repository URL with an unambiguous path")
	}
	publicURL := m.cfg.Directory.Gitea.PublicURL
	if publicURL == "" {
		publicURL = m.cfg.Auth.IssuerURL
	}
	public, _ := url.Parse(publicURL)
	managed := sameGitOrigin(repo, public)
	host := strings.ToLower(repo.Hostname())
	if !managed && !slices.Contains(settings.Git.AllowedHosts, host) {
		return api.GitContext{}, "", invalid("git.repo_url must use an allowed Git host")
	}
	if !commitSHA.MatchString(git.CommitSHA) {
		return api.GitContext{}, "", invalid("git.commit must be a full hexadecimal Git commit ID")
	}
	if len(git.Patch) > settings.Server.MaxPatchBytes {
		return api.GitContext{}, "", invalid("git.patch exceeds %d bytes", settings.Server.MaxPatchBytes)
	}
	if internalURL := m.cfg.Git.InternalCloneURL; internalURL != "" {
		internal, err := config.ParseGitOrigin(internalURL)
		if err != nil {
			return api.GitContext{}, "", err
		}
		if managed {
			internal.Path, internal.RawPath = repo.Path, repo.RawPath
			git.RepoURL = internal.String()
			return git, token, nil
		}
		if strings.EqualFold(repo.Hostname(), internal.Hostname()) {
			return git, "", nil
		}
	}
	if repo.Scheme != "https" || (!managed && (gitPort(repo) != 443 || !slices.Contains(settings.Git.CredentialHosts, host))) {
		token = ""
	}
	return git, token, nil
}

func sameGitOrigin(repo, origin *url.URL) bool {
	return origin != nil && repo.Scheme == origin.Scheme &&
		strings.EqualFold(repo.Hostname(), origin.Hostname()) && gitPort(repo) == gitPort(origin)
}

func gitPort(u *url.URL) uint64 {
	if port := u.Port(); port != "" || strings.HasSuffix(u.Host, ":") {
		number, err := strconv.ParseUint(port, 10, 16)
		if err != nil {
			return 0
		}
		return number
	}
	if u.Scheme == "https" {
		return 443
	}
	return 80
}

func validRepoPath(u *url.URL) bool {
	path := u.EscapedPath()
	if path == "/" || !strings.HasPrefix(path, "/") || strings.Contains(path, "//") {
		return false
	}
	// Reject paths that can change meaning after HTTP decoding or normalization.
	for _, raw := range strings.Split(path, "/") {
		part, err := url.PathUnescape(raw)
		if err != nil || part == "." || part == ".." || strings.ContainsAny(part, "/\\?#%") ||
			strings.ContainsFunc(part, unicode.IsControl) {
			return false
		}
	}
	return true
}
