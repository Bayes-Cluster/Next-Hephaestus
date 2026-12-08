package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
)

// The random lookup salt is carried in the cookie, alongside the session secret.
func sessionHash(token string) (string, error) {
	salt, secret, ok := strings.Cut(token, ".")
	if !ok || len(salt) != 22 || len(secret) != 43 {
		return "", errors.New("invalid session token")
	}
	hash := sha256.Sum256([]byte(token))
	return hex.EncodeToString(hash[:]), nil
}

func (s *Store) NewSession(ctx context.Context, tenantID string, groups []string, expires time.Time) (string, error) {
	var entropy [48]byte
	if _, err := rand.Read(entropy[:]); err != nil {
		return "", err
	}
	token := base64.RawURLEncoding.EncodeToString(entropy[:16]) + "." + base64.RawURLEncoding.EncodeToString(entropy[16:])
	hash, _ := sessionHash(token)
	data, err := json.Marshal(groups)
	if err != nil {
		return "", err
	}
	err = s.transaction(ctx, func(tx *sql.Tx) error {
		now := time.Now().Unix()
		if _, err := tx.ExecContext(ctx, s.bind("DELETE FROM sessions WHERE expires_at <= ?"), now); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, s.bind("DELETE FROM app_login_grants WHERE expires_at <= ?"), now); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, s.bind("INSERT INTO sessions (token_hash,tenant_id,groups_json,expires_at) VALUES (?,?,?,?)"), hash, tenantID, string(data), expires.Unix())
		return err
	})
	return token, err
}

// SessionHash names the browser session a cookie carries: it is the stored row's key, so
// logout invalidates every proxy grant minted from the session.
func SessionHash(token string) (string, error) {
	return sessionHash(token)
}

// ErrTenantSuspended marks a live session whose tenant is suspended. The middleware answers
// it like any invalid session, so a suspension leaves no working browser session behind.
var ErrTenantSuspended = errors.New("tenant suspended")

// SessionAlive reports whether the session a proxy grant was minted from still exists and has
// not expired. Existence alone is not enough: the expired-session sweep runs at the next
// login, so the deadline rules here.
func (s *Store) SessionAlive(ctx context.Context, tokenHash string) (bool, error) {
	var n int
	err := s.db.QueryRowContext(ctx, s.bind("SELECT COUNT(*) FROM sessions WHERE token_hash=? AND expires_at>?"), tokenHash, time.Now().Unix()).Scan(&n)
	return n == 1, err
}

// RedeemAppLoginGrant records the first redemption of an app-login grant and reports whether
// this call was it. A second redemption of the same grant is a replay.
func (s *Store) RedeemAppLoginGrant(ctx context.Context, grantHash, tenantID string, expires int64) (bool, error) {
	result, err := s.db.ExecContext(ctx, s.bind(`INSERT INTO app_login_grants (grant_hash,tenant_id,expires_at) VALUES (?,?,?)
		ON CONFLICT (grant_hash) DO NOTHING`), grantHash, tenantID, expires)
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	return n == 1, err
}

func (s *Store) Session(ctx context.Context, token string) (api.AdminTenantInfo, []string, error) {
	hash, err := sessionHash(token)
	if err != nil {
		return api.AdminTenantInfo{}, nil, err
	}
	var id, data string
	if err := s.db.QueryRowContext(ctx, s.bind("SELECT tenant_id,groups_json FROM sessions WHERE token_hash=? AND expires_at>?"), hash, time.Now().Unix()).Scan(&id, &data); err != nil {
		return api.AdminTenantInfo{}, nil, err
	}
	var groups []string
	if err := json.Unmarshal([]byte(data), &groups); err != nil {
		return api.AdminTenantInfo{}, nil, err
	}
	t, err := s.Tenant(ctx, id)
	if err == nil && t.Status == "suspended" {
		return api.AdminTenantInfo{}, nil, ErrTenantSuspended
	}
	return t, groups, err
}

func (s *Store) RevokeSession(ctx context.Context, token string) error {
	hash, err := sessionHash(token)
	if err != nil {
		return nil
	}
	_, err = s.db.ExecContext(ctx, s.bind("DELETE FROM sessions WHERE token_hash=?"), hash)
	return err
}
