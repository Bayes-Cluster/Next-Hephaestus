package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"

	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
)

var ErrAvatarConflict = errors.New("avatar source is already locked")

func newAvatarSeed() (string, error) {
	var entropy [16]byte
	if _, err := rand.Read(entropy[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(entropy[:]), nil
}

func (s *Store) ensureAvatarSeed(ctx context.Context, t *api.AdminTenantInfo) error {
	if t.AvatarSeed != "" {
		return nil
	}
	seed, err := newAvatarSeed()
	if err != nil {
		return err
	}
	return s.db.QueryRowContext(ctx, s.bind(`UPDATE tenants SET avatar_seed=CASE WHEN avatar_seed='' THEN ? ELSE avatar_seed END
		WHERE id=? RETURNING avatar_seed`), seed, t.ID).Scan(&t.AvatarSeed)
}

// FinalizeAvatar persists the chosen source and first available PNG before any remote upload.
func (s *Store) FinalizeAvatar(ctx context.Context, id, source, image string) (api.AdminTenantInfo, error) {
	t, err := scanTenant(s.db.QueryRowContext(ctx, s.bind(`UPDATE tenants SET avatar_source=?,
		avatar_png=CASE WHEN avatar_png='' THEN ? ELSE avatar_png END
		WHERE id=? AND (avatar_source='' OR avatar_source=?) RETURNING `+tenantFields), source, image, id, source))
	if errors.Is(err, sql.ErrNoRows) {
		if _, err := s.Tenant(ctx, id); err != nil {
			return t, err
		}
		return t, ErrAvatarConflict
	}
	return t, err
}

func (s *Store) AvatarPNG(ctx context.Context, id string) (string, error) {
	var image string
	err := s.db.QueryRowContext(ctx, s.bind("SELECT avatar_png FROM tenants WHERE id=? AND avatar_png<>''"), id).Scan(&image)
	return image, err
}

// SyncAvatar serializes uploads using the tenant row lock (SQLite serializes writers).
func (s *Store) SyncAvatar(ctx context.Context, id string, upload func(api.AdminTenantInfo, string) error) error {
	return s.transaction(ctx, func(tx *sql.Tx) error {
		t, err := scanTenant(tx.QueryRowContext(ctx, s.bind(`UPDATE tenants SET avatar_gitea_synced=FALSE
			WHERE id=? AND avatar_gitea_synced=FALSE AND avatar_png<>'' RETURNING `+tenantFields), id))
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		var image string
		if err := tx.QueryRowContext(ctx, s.bind("SELECT avatar_png FROM tenants WHERE id=?"), id).Scan(&image); err != nil {
			return err
		}
		if err := upload(t, image); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, s.bind("UPDATE tenants SET avatar_gitea_synced=TRUE WHERE id=?"), id)
		return err
	})
}
