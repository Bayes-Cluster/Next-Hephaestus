package store

import (
	"testing"

	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
)

func TestGitCredentials(t *testing.T) {
	ctx := t.Context()
	db := groupStore(t)
	created, err := db.AddGitCredential(ctx, "alice", api.GitCredentialBinding{Host: "github.com", SecretName: "github"})
	if err != nil || !created {
		t.Fatalf("bind github: created=%v %v", created, err)
	}
	// A host binds once; a repeat keeps the first secret.
	created, err = db.AddGitCredential(ctx, "alice", api.GitCredentialBinding{Host: "github.com", SecretName: "other"})
	if err != nil || created {
		t.Fatalf("rebind github: created=%v %v", created, err)
	}
	if _, err := db.AddGitCredential(ctx, "alice", api.GitCredentialBinding{Host: "git.example.com", SecretName: "example"}); err != nil {
		t.Fatal(err)
	}
	// Bob's bindings are his own.
	if _, err := db.AddGitCredential(ctx, "bob", api.GitCredentialBinding{Host: "github.com", SecretName: "bob-secret"}); err != nil {
		t.Fatal(err)
	}
	items, err := db.GitCredentials(ctx, "alice")
	if err != nil || len(items) != 2 {
		t.Fatalf("alice bindings = %v, %v", items, err)
	}
	if items[0].Host != "git.example.com" || items[0].SecretName != "example" || items[1].SecretName != "github" {
		t.Fatalf("unexpected bindings %+v", items)
	}
	item, err := db.GitCredential(ctx, "alice", "github.com")
	if err != nil || item.SecretName != "github" {
		t.Fatalf("lookup github: %+v, %v", item, err)
	}
	if _, err := db.GitCredential(ctx, "alice", "gitlab.example.com"); err == nil {
		t.Fatal("missing host returned a binding")
	}
	host, err := db.GitCredentialForSecret(ctx, "alice", "example")
	if err != nil || host != "git.example.com" {
		t.Fatalf("secret lookup = %q, %v", host, err)
	}
	if host, err = db.GitCredentialForSecret(ctx, "alice", "unbound"); err != nil || host != "" {
		t.Fatalf("unbound secret = %q, %v", host, err)
	}
	deleted, err := db.DeleteGitCredential(ctx, "alice", "github.com")
	if err != nil || !deleted {
		t.Fatalf("unbind github: deleted=%v %v", deleted, err)
	}
	if deleted, err = db.DeleteGitCredential(ctx, "alice", "github.com"); err != nil || deleted {
		t.Fatalf("repeat unbind: deleted=%v %v", deleted, err)
	}
	if _, err := db.GitCredential(ctx, "alice", "github.com"); err == nil {
		t.Fatal("unbound host still resolves")
	}
}
