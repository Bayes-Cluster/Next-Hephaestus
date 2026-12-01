package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
)

func TestSyncAvatarReleasesConnection(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	db, err := Open(ctx, "sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.db.ExecContext(ctx, `INSERT INTO tenants (id,issuer,username,email,namespace,auth_source,status,role,created_at,avatar_png)
		VALUES ('id','issuer','alice','','u-alice','local','active','member',1,'image')`); err != nil {
		t.Fatal(err)
	}
	failed := errors.New("upload failed")
	if err := db.SyncAvatar(ctx, "id", func(api.AdminTenantInfo, string) error { return failed }); !errors.Is(err, failed) {
		t.Fatalf("failed upload returned %v", err)
	}
	started := make(chan struct{})
	release := make(chan struct{})
	first := make(chan error, 1)
	go func() {
		first <- db.SyncAvatar(ctx, "id", func(api.AdminTenantInfo, string) error {
			close(started)
			<-release
			return nil
		})
	}()
	select {
	case <-started:
	case err := <-first:
		t.Fatalf("retry exited before upload: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	second := make(chan error, 1)
	go func() {
		second <- db.SyncAvatar(ctx, "id", func(api.AdminTenantInfo, string) error {
			return errors.New("duplicate upload")
		})
	}()
	readCtx, cancelRead := context.WithTimeout(ctx, time.Second)
	_, readErr := db.Tenant(readCtx, "id")
	cancelRead()
	close(release)
	if err := <-first; err != nil {
		t.Fatal(err)
	}
	if err := <-second; err != nil {
		t.Fatal(err)
	}
	if readErr != nil {
		t.Fatalf("read during upload: %v", readErr)
	}
	tenant, err := db.Tenant(ctx, "id")
	if err != nil || !tenant.AvatarGiteaSynced {
		t.Fatalf("avatar sync was not persisted: %v, %v", tenant.AvatarGiteaSynced, err)
	}
}
