package store

import (
	"context"
	"database/sql"

	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
)

// GitCredentials lists a tenant's Git host bindings, newest host last.
func (s *Store) GitCredentials(ctx context.Context, tenant string) ([]api.GitCredentialBinding, error) {
	rows, err := s.db.QueryContext(ctx, s.bind("SELECT host,secret_name FROM git_credentials WHERE tenant_id=? ORDER BY host"), tenant)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []api.GitCredentialBinding{}
	for rows.Next() {
		var item api.GitCredentialBinding
		if err := rows.Scan(&item.Host, &item.SecretName); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

// GitCredential returns the binding for one host. The caller tells missing rows apart from a
// zero-value binding by checking Host.
func (s *Store) GitCredential(ctx context.Context, tenant, host string) (api.GitCredentialBinding, error) {
	var item api.GitCredentialBinding
	err := s.db.QueryRowContext(ctx, s.bind("SELECT host,secret_name FROM git_credentials WHERE tenant_id=? AND host=?"), tenant, host).Scan(&item.Host, &item.SecretName)
	return item, err
}

// AddGitCredential binds one host per tenant. A host already bound keeps its binding, so the
// caller answers ALREADY_EXISTS.
func (s *Store) AddGitCredential(ctx context.Context, tenant string, value api.GitCredentialBinding) (bool, error) {
	result, err := s.db.ExecContext(ctx, s.bind("INSERT INTO git_credentials (tenant_id,host,secret_name) VALUES (?,?,?) ON CONFLICT DO NOTHING"), tenant, value.Host, value.SecretName)
	return changed(result, err)
}

func (s *Store) DeleteGitCredential(ctx context.Context, tenant, host string) (bool, error) {
	result, err := s.db.ExecContext(ctx, s.bind("DELETE FROM git_credentials WHERE tenant_id=? AND host=?"), tenant, host)
	return changed(result, err)
}

// GitCredentialForSecret names the host a secret is bound to, if any. Secret deletion and key
// removal refuse while a binding holds.
func (s *Store) GitCredentialForSecret(ctx context.Context, tenant, secret string) (string, error) {
	var host string
	err := s.db.QueryRowContext(ctx, s.bind("SELECT host FROM git_credentials WHERE tenant_id=? AND secret_name=? LIMIT 1"), tenant, secret).Scan(&host)
	if err == nil {
		return host, nil
	}
	if err == sql.ErrNoRows {
		return "", nil
	}
	return "", err
}
