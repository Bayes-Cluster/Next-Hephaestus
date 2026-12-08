package k8s

import (
	"context"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
)

// gitAuth names the credential source a clone uses: a short-lived copy Secret minted from the
// client's Git headers, or a tenant vault secret bound to the host. The two never combine.
type gitAuth struct {
	token string // mint a heph-git-* Secret from this token (client Git headers)
	vault string // mount heph-sec-<name> directly (vault binding for the host); full Secret name
}

// gitInputs carries the clone plumbing podTemplate needs: the heph-git-* name backing the patch
// ConfigMap and copy Secret, the resolved credential source, and where the checkout lands.
type gitInputs struct {
	name         string // heph-git-* ConfigMap/Secret name; empty when the request carries no Git
	auth         gitAuth
	clone        gitCloneSpec
	optionalAuth bool // the auth mount tolerates a swept or missing Secret (DevPod restarts)
}

// gitCloneSpec describes where the git-clone init container puts the checkout and which volume
// carries it. Jobs clone into a fresh EmptyDir the main container mounts at /workspace/src; a
// DevPod clones into its persistent workspace and skips an existing checkout.
type gitCloneSpec struct {
	target    string // clone target path inside the init container
	initMount string // mount path of the clone volume in the init container
	volume    string // name of the volume carrying the target
	mainMount string // where the main container mounts the checkout; empty keeps the workspace mount
	reuse     bool   // skip the clone when the target already holds a checkout
}

func jobCloneSpec() gitCloneSpec {
	return gitCloneSpec{target: "/source", initMount: "/source", volume: "source", mainMount: "/workspace/src"}
}

func (m *Jobs) gitCloneInput(ctx context.Context, settings *config.Config, git api.GitContext, token, ns string) (api.GitContext, gitAuth, error) {
	var auth gitAuth
	repo, err := url.Parse(git.RepoURL)
	if err != nil || repo.Hostname() == "" || (repo.Scheme != "https" && repo.Scheme != "http") || gitPort(repo) == 0 ||
		repo.User != nil || repo.ForceQuery || repo.RawQuery != "" || strings.Contains(git.RepoURL, "#") || !validRepoPath(repo) {
		return api.GitContext{}, auth, invalid("git.repo_url must be an HTTP(S) repository URL with an unambiguous path")
	}
	publicURL := m.cfg.Directory.Gitea.PublicURL
	if publicURL == "" {
		publicURL = m.cfg.Auth.IssuerURL
	}
	public, _ := url.Parse(publicURL)
	managed := sameGitOrigin(repo, public)
	host := strings.ToLower(repo.Hostname())
	if !managed && !slices.Contains(settings.Git.AllowedHosts, host) {
		return api.GitContext{}, auth, invalid("git.repo_url must use an allowed Git host")
	}
	if !commitSHA.MatchString(git.CommitSHA) {
		return api.GitContext{}, auth, invalid("git.commit must be a full hexadecimal Git commit ID")
	}
	if len(git.Patch) > settings.Server.MaxPatchBytes {
		return api.GitContext{}, auth, invalid("git.patch exceeds %d bytes", settings.Server.MaxPatchBytes)
	}
	if internalURL := m.cfg.Git.InternalCloneURL; internalURL != "" {
		internal, err := config.ParseGitOrigin(internalURL)
		if err != nil {
			return api.GitContext{}, auth, err
		}
		if managed {
			internal.Path, internal.RawPath = repo.Path, repo.RawPath
			git.RepoURL = internal.String()
			return git, gitAuth{token: token}, nil
		}
		if strings.EqualFold(repo.Hostname(), internal.Hostname()) {
			return git, auth, nil
		}
	}
	if repo.Scheme != "https" || (!managed && (gitPort(repo) != 443 || !slices.Contains(settings.Git.CredentialHosts, host))) {
		token = ""
	}
	// Without client headers, an external clone falls back to the vault binding for its host.
	// The managed origin keeps its token fallback above.
	if token == "" && !managed && repo.Scheme == "https" && gitPort(repo) == 443 {
		if vault := m.boundGitSecret(ctx, ns, host); vault != "" {
			return git, gitAuth{vault: vault}, nil
		}
	}
	return git, gitAuth{token: token}, nil
}

// boundGitSecret resolves the tenant vault binding for one host into the vault Secret's full
// name. Anything that cannot be answered — no store, unknown namespace, no binding — yields no
// credential, exactly the failure mode the platform had before bindings existed.
func (m *Jobs) boundGitSecret(ctx context.Context, ns, host string) string {
	if m.dataStore == nil {
		return ""
	}
	tenant, err := m.dataStore.TenantByNamespace(ctx, ns)
	if err != nil {
		return ""
	}
	binding, err := m.dataStore.GitCredential(ctx, tenant.ID, host)
	if err != nil || binding.SecretName == "" {
		return ""
	}
	return secretPrefix + binding.SecretName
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
