package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	"github.com/google/uuid"
)

const apiTokenColumns = `id,tenant_id,name,scope_json,expires_at,created_at`

// liveAPIToken selects the tokens that neither expired nor were revoked at the given moment.
const liveAPIToken = `revoked_at IS NULL AND expires_at>?`

func scanAPIToken(row scanner) (t api.APIToken, err error) {
	var scope string
	var expires, created int64
	if err = row.Scan(&t.ID, &t.TenantID, &t.Name, &scope, &expires, &created); err != nil {
		return t, err
	}
	if err = json.Unmarshal([]byte(scope), &t.Scope); err != nil {
		return t, err
	}
	t.ExpiresAt, t.CreatedAt = time.Unix(expires, 0).UTC(), time.Unix(created, 0).UTC()
	return t, nil
}

// CreateAPIToken stores a token for its tenant under the hash of its plaintext, which never
// reaches the store. It assigns the ID and creation time and returns the record. The rows of
// tokens that expired or were revoked are removed with it.
func (s *Store) CreateAPIToken(ctx context.Context, t api.APIToken, hash, actor string) (api.APIToken, error) {
	scope, err := json.Marshal(t.Scope)
	if err != nil {
		return t, err
	}
	now := time.Now().Unix()
	t.ID = uuid.NewString()
	// The record answers with the times it is stored at, to the second.
	t.ExpiresAt, t.CreatedAt = time.Unix(t.ExpiresAt.Unix(), 0).UTC(), time.Unix(now, 0).UTC()
	err = s.transaction(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, s.bind("DELETE FROM api_tokens WHERE expires_at<=? OR revoked_at IS NOT NULL"), now); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, s.bind("INSERT INTO api_tokens (id,tenant_id,name,token_hash,scope_json,expires_at,created_at) VALUES (?,?,?,?,?,?,?)"),
			t.ID, t.TenantID, t.Name, hash, string(scope), t.ExpiresAt.Unix(), now); err != nil {
			return err
		}
		detail, err := json.Marshal(t)
		if err != nil {
			return err
		}
		return s.audit(ctx, tx, actor, "token.create", t.ID, string(detail))
	})
	return t, err
}

// APIToken resolves the hash of a token to its record while the token is live. An unknown,
// expired or revoked token returns sql.ErrNoRows.
func (s *Store) APIToken(ctx context.Context, hash string) (api.APIToken, error) {
	return scanAPIToken(s.db.QueryRowContext(ctx, s.bind("SELECT "+apiTokenColumns+" FROM api_tokens WHERE token_hash=? AND "+liveAPIToken),
		hash, time.Now().Unix()))
}

// APITokens lists the live tokens of a tenant, oldest first.
func (s *Store) APITokens(ctx context.Context, tenantID string) ([]api.APIToken, error) {
	rows, err := s.db.QueryContext(ctx, s.bind("SELECT "+apiTokenColumns+" FROM api_tokens WHERE tenant_id=? AND "+liveAPIToken+" ORDER BY created_at,id"),
		tenantID, time.Now().Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	tokens := []api.APIToken{}
	for rows.Next() {
		t, err := scanAPIToken(rows)
		if err != nil {
			return nil, err
		}
		tokens = append(tokens, t)
	}
	return tokens, rows.Err()
}

// RevokeAPIToken revokes one live token of its tenant. A token that is missing, spent or
// belongs to another tenant returns sql.ErrNoRows.
func (s *Store) RevokeAPIToken(ctx context.Context, tenantID, id, actor string) error {
	now := time.Now().Unix()
	return s.transaction(ctx, func(tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, s.bind("UPDATE api_tokens SET revoked_at=? WHERE id=? AND tenant_id=? AND "+liveAPIToken), now, id, tenantID, now)
		if err != nil {
			return err
		}
		count, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if count == 0 {
			return sql.ErrNoRows
		}
		return s.audit(ctx, tx, actor, "token.revoke", id, "{}")
	})
}
