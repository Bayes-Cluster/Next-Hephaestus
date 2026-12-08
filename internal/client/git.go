package client

import (
	"context"
	"fmt"
	"net/url"
	"os/exec"
	"strings"
	"unicode/utf8"

	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
)

// GitOrigin reports the raw origin URL of a checkout, or an error when dir is not a repo with
// an origin remote. It is the caller's way of telling "not a checkout" apart from "a checkout
// whose origin cannot map to an HTTP(S) clone URL", which GitContext refuses.
func GitOrigin(ctx context.Context, dir string) (string, error) {
	origin, err := gitOutput(ctx, dir, "remote", "get-url", "origin")
	return strings.TrimSpace(origin), err
}

func GitContext(ctx context.Context, dir string, dirty bool) (api.GitContext, error) {
	origin, err := gitOutput(ctx, dir, "remote", "get-url", "origin")
	if err != nil {
		return api.GitContext{}, err
	}
	repo, err := gitURL(strings.TrimSpace(origin))
	if err != nil {
		return api.GitContext{}, err
	}
	head, err := gitOutput(ctx, dir, "rev-parse", "--verify", "HEAD")
	if err != nil {
		return api.GitContext{}, err
	}
	result := api.GitContext{RepoURL: repo, CommitSHA: strings.TrimSpace(head)}
	if dirty {
		result.Patch, err = gitOutput(ctx, dir, "diff", "--binary", "--no-color", "--no-ext-diff", "--no-textconv", "--src-prefix=a/", "--dst-prefix=b/", "HEAD", "--", ":/")
		if err != nil {
			return api.GitContext{}, err
		}
		if !utf8.ValidString(result.Patch) {
			return api.GitContext{}, fmt.Errorf("Git diff is not valid UTF-8")
		}
	}
	return result, nil
}

func gitOutput(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	data, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("git %s: %w", args[0], err)
	}
	return string(data), nil
}

func gitURL(origin string) (string, error) {
	if !strings.Contains(origin, "://") {
		login, repo, found := strings.Cut(origin, ":")
		if user, host, ok := strings.Cut(login, "@"); found && ok && user == "git" && host != "" && repo != "" {
			origin = (&url.URL{Scheme: "https", Host: host, Path: "/" + strings.TrimPrefix(repo, "/")}).String()
		}
	}
	u, err := url.Parse(origin)
	if err != nil || u.Hostname() == "" || u.Path == "" || u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("origin must be a Git HTTP(S) remote or a standard Git SSH remote")
	}
	switch {
	case u.Scheme == "ssh" && u.User != nil && u.User.String() == "git" && (u.Port() == "" || u.Port() == "22"):
		u.Scheme, u.User, u.Host = "https", nil, u.Hostname()
	case (u.Scheme == "https" || u.Scheme == "http") && u.User == nil:
	default:
		return "", fmt.Errorf("origin must map to a Git HTTP(S) URL without embedded credentials")
	}
	return u.String(), nil
}
