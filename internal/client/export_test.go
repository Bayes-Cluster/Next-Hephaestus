package client

import (
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func SetTestTransport(c *Client, transport http.RoundTripper) {
	c.http.Transport = transport
}

func MakeTestRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	git := func(args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %s (%v)", args, output, err)
		}
	}
	git("init", "-q")
	git("remote", "add", "origin", "https://github.com/example/project.git")
	file := filepath.Join(dir, "train.py")
	if err := os.WriteFile(file, []byte("old\n"), 0600); err != nil {
		t.Fatal(err)
	}
	git("add", "train.py")
	git("-c", "user.name=Test", "-c", "user.email=test@example.com", "-c", "commit.gpgsign=false", "commit", "-qm", "initial")
	if err := os.WriteFile(file, []byte("new\n"), 0600); err != nil {
		t.Fatal(err)
	}
	return dir
}
