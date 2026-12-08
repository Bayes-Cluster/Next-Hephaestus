package client

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// probeRepo prepares a checkout with the origin remote and credential helper a test asks
// for, under an isolated HOME with no ambient Git config, so a machine-level credential
// helper cannot flip the expectations.
func probeRepo(t *testing.T, origin, helper string) string {
	t.Helper()
	home := t.TempDir()
	dir := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	empty := filepath.Join(home, "empty-gitconfig")
	if err := os.WriteFile(empty, nil, 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", empty)
	t.Setenv("GIT_CONFIG_SYSTEM", empty)
	git := func(args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %s (%v)", args, out, err)
		}
	}
	git("init", "-q")
	if origin != "" {
		git("remote", "add", "origin", origin)
	}
	if helper != "" {
		git("config", "credential.helper", helper)
	}
	return dir
}

func TestProbeGitCredential(t *testing.T) {
	const helper = "!f() { echo username=alice; echo password=secret; }; f"
	const repoURL = "https://git.example.com/org/repo.git"
	t.Run("helper answers", func(t *testing.T) {
		dir := probeRepo(t, repoURL, helper)
		repo, username, ok, err := ProbeGitCredential(context.Background(), dir)
		if err != nil || !ok {
			t.Fatalf("ProbeGitCredential = %q, %t, %v", repo, ok, err)
		}
		if repo != repoURL || username != "alice" {
			t.Fatalf("probe = %q, user %q", repo, username)
		}
	})
	t.Run("ssh origin is normalized", func(t *testing.T) {
		dir := probeRepo(t, "git@git.example.com:org/repo.git", helper)
		repo, username, ok, err := ProbeGitCredential(context.Background(), dir)
		if err != nil || !ok {
			t.Fatalf("ProbeGitCredential = %q, %t, %v", repo, ok, err)
		}
		if repo != repoURL || username != "alice" {
			t.Fatalf("probe = %q, user %q", repo, username)
		}
	})
	t.Run("no helper", func(t *testing.T) {
		dir := probeRepo(t, repoURL, "")
		if _, _, ok, err := ProbeGitCredential(context.Background(), dir); err != nil || ok {
			t.Fatalf("probe without a helper = ok %t, %v", ok, err)
		}
	})
	t.Run("bad origin", func(t *testing.T) {
		dir := probeRepo(t, "https://git.example.com", helper)
		if _, _, ok, err := ProbeGitCredential(context.Background(), dir); err == nil || ok {
			t.Fatalf("probe with a pathless origin = ok %t, %v", ok, err)
		}
	})
	t.Run("not a checkout", func(t *testing.T) {
		if _, _, ok, err := ProbeGitCredential(context.Background(), t.TempDir()); err == nil || ok {
			t.Fatalf("probe outside a checkout = ok %t, %v", ok, err)
		}
	})
}

// The submission path and the probe must agree on the credential the helper yields.
func TestProbeMatchesSubmission(t *testing.T) {
	dir := probeRepo(t, "https://git.example.com/org/repo.git", "!f() { echo username=alice; echo password=secret; }; f")
	_, username, ok, err := ProbeGitCredential(context.Background(), dir)
	if err != nil || !ok {
		t.Fatalf("ProbeGitCredential = %t, %v", ok, err)
	}
	ctx := WithLocalGitCredential(context.Background(), dir, "https://git.example.com/org/repo.git", func(string) {
		t.Fatal("WithLocalGitCredential warned despite a usable credential")
	})
	if ctx.Value(gitCredentialKey{}) == nil {
		t.Fatal("submission context carries no credential")
	}
	if username != "alice" {
		t.Fatalf("probe user = %q", username)
	}
}
