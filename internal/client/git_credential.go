package client

import (
	"context"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"time"
	"unicode"

	"golang.org/x/net/http/httpguts"
)

type gitCredentialKey struct{}

type gitCredential struct {
	username, secret string
}

const MissingLocalGitCredential = "local Git credential unavailable; using the Hephaestus login-token fallback"

// WithLocalGitCredential resolves credentials once for this submission.
func WithLocalGitCredential(ctx context.Context, dir, repo string, warn func(string)) context.Context {
	credential := lookupGitCredential(ctx, dir, repo)
	if credential.secret == "" {
		warn(MissingLocalGitCredential)
		return ctx
	}
	return context.WithValue(ctx, gitCredentialKey{}, credential)
}

// ProbeGitCredential mirrors a submission's Git context: it resolves the checkout's origin
// remote and asks the local credential helper for it. ok is false when the helper yields no
// usable credential; err reports a checkout with no origin to probe. Only the username is
// returned, never the secret.
func ProbeGitCredential(ctx context.Context, dir string) (repo, username string, ok bool, err error) {
	origin, err := gitOutput(ctx, dir, "remote", "get-url", "origin")
	if err != nil {
		return "", "", false, err
	}
	if repo, err = gitURL(strings.TrimSpace(origin)); err != nil {
		return "", "", false, err
	}
	credential := lookupGitCredential(ctx, dir, repo)
	return repo, credential.username, credential.secret != "", nil
}

func lookupGitCredential(ctx context.Context, dir, repo string) gitCredential {
	u, err := url.Parse(repo)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.Path == "" ||
		u.User != nil || u.ForceQuery || u.RawQuery != "" || u.Fragment != "" ||
		strings.ContainsFunc(u.Path, unicode.IsControl) {
		return gitCredential{}
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", "-c", "credential.interactive=false", "credential", "fill")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GIT_ASKPASS=", "SSH_ASKPASS=", "GCM_INTERACTIVE=Never",
		"GIT_TRACE=0", "GIT_TRACE_PACKET=0", "GIT_TRACE_CURL=0", "GIT_TRACE2=0", "GIT_TRACE2_EVENT=0", "GIT_TRACE2_PERF=0")
	cmd.Stdin = strings.NewReader("url=" + u.String() + "\n\n")
	cmd.WaitDelay = time.Second
	out, err := cmd.Output()
	if err != nil {
		return gitCredential{}
	}
	var credential gitCredential
	for _, line := range strings.Split(string(out), "\n") {
		key, value, _ := strings.Cut(line, "=")
		switch key {
		case "username":
			credential.username = value
		case "password":
			credential.secret = value
		}
	}
	if credential.username == "" || !httpguts.ValidHeaderFieldValue(credential.username) ||
		!httpguts.ValidHeaderFieldValue(credential.secret) {
		return gitCredential{}
	}
	return credential
}
