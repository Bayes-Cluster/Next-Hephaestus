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
		if _, err := tx.ExecContext(ctx, s.bind("DELETE FROM sessions WHERE expires_at <= ?"), time.Now().Unix()); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, s.bind("INSERT INTO sessions (token_hash,tenant_id,groups_json,expires_at) VALUES (?,?,?,?)"), hash, tenantID, string(data), expires.Unix())
		return err
	})
	return token, err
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
