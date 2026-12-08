package server

import (
	"path/filepath"
	"testing"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/auth"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/k8s"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/store"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/tenant"
	core "k8s.io/api/core/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes"
	k8sfake "k8s.io/client-go/kubernetes/fake"
)

// gitCredentialRig is a tokenRig whose cluster accepts one external Git host, with the vault
// secret a binding needs already in the tenant namespace.
type gitCredentialRig struct {
	tokenRig
	client kubernetes.Interface
}

func newGitCredentialRig(t *testing.T) gitCredentialRig {
	t.Helper()
	cfg, err := config.Load("../../configs/server.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Auth = config.Auth{AdminUsernames: []string{"admin"}, DevStaticTokens: map[string]string{
		"fixture-admin": "admin", "fixture-alice": "alice", "fixture-bob": "bob",
	}}
	cfg.Tenant.AutoApprove = true
	cfg.Web.PublicURL = ""
	cfg.Directory.Gitea.PublicURL = "https://gitea.example.com"
	cfg.Git.AllowedHosts = []string{"git.example.com", "gitea.example.com"}
	v, err := auth.NewStaticVerifier(cfg.Auth)
	if err != nil {
		t.Fatal(err)
	}
	dsn := filepath.Join(t.TempDir(), "git-credentials.db")
	db, err := store.Open(t.Context(), "sqlite", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	client := k8sfake.NewSimpleClientset()
	dyn := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme())
	s := gitCredentialRig{
		tokenRig: tokenRig{handler: New(cfg, v, tenant.New(client, dyn, cfg), k8s.New(client, dyn, cfg), nil, nil, Options{Store: db}), cfg: cfg, verifier: v, db: db},
		client:   client,
	}
	secret := &core.Secret{ObjectMeta: meta.ObjectMeta{Name: "heph-sec-github", Namespace: "u-alice",
		Labels: map[string]string{"hephaestus.dev/managed-by": "user-secret"}},
		Data: map[string][]byte{"username": []byte("cnb"), "token": []byte("t"), "extra": []byte("x")}}
	if _, err := client.CoreV1().Secrets("u-alice").Create(t.Context(), secret, meta.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestGitCredentialRoutes(t *testing.T) {
	s := newGitCredentialRig(t)
	ctx := t.Context()
	const bind = `{"host":"git.example.com","secret_name":"github"}`

	// A read token lists bindings; it may not bind or unbind. Neither may a write-scope token:
	// binding stays interactive, like the vault secret CRUD it depends on.
	s.call(t, "fixture-alice", "GET", "/api/v1/git-credentials", "", 200, "[]")
	reader := s.issue(t, "alice", `{"name":"reader","scope":["read:rest"],"expires_in":3600}`)
	s.call(t, reader.Token, "GET", "/api/v1/git-credentials", "", 200, "[]")
	s.call(t, reader.Token, "POST", "/api/v1/git-credentials", bind, 403, "FORBIDDEN")
	s.call(t, reader.Token, "DELETE", "/api/v1/git-credentials/git.example.com", "", 403, "FORBIDDEN")
	writer := s.issue(t, "alice", `{"name":"writer","scope":["rest"],"expires_in":3600}`)
	s.call(t, writer.Token, "GET", "/api/v1/git-credentials", "", 200, "[]")
	s.call(t, writer.Token, "POST", "/api/v1/git-credentials", bind, 403, "FORBIDDEN")
	s.call(t, writer.Token, "DELETE", "/api/v1/git-credentials/git.example.com", "", 403, "FORBIDDEN")

	// Validation refuses the hosts a binding must never take.
	s.call(t, "fixture-alice", "POST", "/api/v1/git-credentials", `{"host":"https://git.example.com/x","secret_name":"github"}`, 400, "bare hostname")
	s.call(t, "fixture-alice", "POST", "/api/v1/git-credentials", `{"host":"git.example.com:8443","secret_name":"github"}`, 400, "bare hostname")
	s.call(t, "fixture-alice", "POST", "/api/v1/git-credentials", `{"host":"github.com","secret_name":"github"}`, 400, "git.allowed_hosts")
	s.call(t, "fixture-alice", "POST", "/api/v1/git-credentials", `{"host":"gitea.example.com","secret_name":"github"}`, 400, "platform Git host")
	s.call(t, "fixture-alice", "POST", "/api/v1/git-credentials", `{"host":"git.example.com","secret_name":"absent"}`, 404, "NOT_FOUND")

	// The happy path binds and answers metadata only.
	s.call(t, "fixture-alice", "POST", "/api/v1/git-credentials", `{"host":"Git.Example.com","secret_name":"github"}`, 201, `{"host":"git.example.com","secret_name":"github"}`)
	s.call(t, "fixture-alice", "GET", "/api/v1/git-credentials", "", 200, `"secret_name":"github"`)
	s.call(t, "fixture-alice", "POST", "/api/v1/git-credentials", bind, 409, "ALREADY_EXISTS")

	// A bound secret refuses deletion and key loss, and keeps rotations that preserve the keys.
	s.call(t, "fixture-alice", "DELETE", "/api/v1/secrets/github", "", 409, "unbind the host first")
	s.call(t, "fixture-alice", "PUT", "/api/v1/secrets/github", `{"extra":"x"}`, 409, "rotation")
	s.call(t, "fixture-alice", "PATCH", "/api/v1/secrets/github", `{"set":{},"remove":["token"]}`, 409, "rotation")
	s.call(t, "fixture-alice", "PATCH", "/api/v1/secrets/github", `{"set":{"token":""}}`, 409, "rotation")
	s.call(t, "fixture-alice", "PATCH", "/api/v1/secrets/github", `{"set":{"token":"rotated"},"remove":["extra"]}`, 200, "github")
	secret, err := s.client.CoreV1().Secrets("u-alice").Get(ctx, "heph-sec-github", meta.GetOptions{})
	if err != nil || string(secret.Data["token"]) != "rotated" || len(secret.Data) != 2 {
		t.Fatalf("rotation = %v, data %v", err, secret.Data)
	}
	// An unbound secret keeps its ordinary lifecycle.
	s.call(t, "fixture-alice", "PUT", "/api/v1/secrets/loose", `{"key":"value"}`, 200, "loose")
	s.call(t, "fixture-alice", "DELETE", "/api/v1/secrets/loose", "", 204, "")

	// Unbinding frees the secret and is idempotent per host.
	s.call(t, "fixture-alice", "DELETE", "/api/v1/git-credentials/git.example.com", "", 204, "")
	s.call(t, "fixture-alice", "DELETE", "/api/v1/git-credentials/git.example.com", "", 404, "NOT_FOUND")
	s.call(t, "fixture-alice", "DELETE", "/api/v1/secrets/github", "", 204, "")
}
