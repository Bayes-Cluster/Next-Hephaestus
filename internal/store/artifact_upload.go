package store

import (
	"context"
	"database/sql"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
)

const archiveUploadOrigin = "idempotency_key LIKE 'upload:%'"

type ArtifactUpload struct {
	ID, VersionID, TenantID, Group string
	Size, Expires                  int64
	Confirmed                      bool
	Namespace                      string
}

func (s *Store) StartArtifactUpload(ctx context.Context, artifact string, u ArtifactUpload) error {
	return s.transaction(ctx, func(tx *sql.Tx) error {
		if err := s.guardGroupReference(ctx, tx, u.Group); err != nil {
			return err
		}
		result, err := tx.ExecContext(ctx, s.bind("UPDATE artifacts SET name=name WHERE id=? AND tenant_id=? AND NOT deleted AND "+artifactGroupAccess), artifact, u.TenantID, u.TenantID)
		if err := artifactChanged(result, err, "artifact is unavailable"); err != nil {
			return err
		}
		now := time.Now().Unix()
		_, err = tx.ExecContext(ctx, s.bind(`UPDATE artifact_imports SET status='failed',error='Upload expired'
			WHERE version_id=? AND source='archive-pending' AND status='importing' AND EXISTS
			(SELECT 1 FROM artifact_uploads u WHERE 'upload:' || u.id=artifact_imports.idempotency_key AND NOT u.confirmed AND u.expires<=?)`), u.VersionID, now)
		if err != nil {
			return err
		}
		result, err = tx.ExecContext(ctx, s.bind(`INSERT INTO artifact_imports
			(version_id,tenant_id,group_id,source,job_uid,idempotency_key,status,created_at)
			SELECT id,?,?, 'archive-pending', '', ?, 'importing', ? FROM artifact_versions
			WHERE id=? AND artifact_id=? AND status='private'
			ON CONFLICT (version_id) DO UPDATE SET source=excluded.source, group_id=excluded.group_id,
				idempotency_key=excluded.idempotency_key, status='importing', error='', recovery_until=0
			WHERE artifact_imports.status='failed' AND artifact_imports.`+archiveUploadOrigin),
			u.TenantID, u.Group, "upload:"+u.ID, time.Now().Unix(), u.VersionID, artifact)
		if err := uploadChanged(result, err); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, s.bind(`INSERT INTO artifact_uploads
			(id,version_id,tenant_id,group_id,size_bytes,expires) VALUES (?,?,?,?,?,?)`),
			u.ID, u.VersionID, u.TenantID, u.Group, u.Size, u.Expires)
		return err
	})
}

func (s *Store) SetArchiveRecoveryDeadline(ctx context.Context, imp ArtifactImport, deadline int64) error {
	_, err := s.db.ExecContext(ctx, s.bind(`UPDATE artifact_imports SET recovery_until=?
		WHERE version_id=? AND source=? AND status='importing' AND recovery_until=?`),
		deadline, imp.ID, imp.Source, imp.RecoveryUntil)
	return err
}

func (s *Store) ResumeArchiveRecovery(ctx context.Context, tenant, group, versionID string) error {
	result, err := s.db.ExecContext(ctx, s.bind(`UPDATE artifact_imports SET recovery_until=0
		WHERE version_id=? AND tenant_id=? AND group_id=? AND status='importing' AND recovery_until=-1`),
		versionID, tenant, group)
	return uploadChanged(result, err)
}

func uploadChanged(result sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err == nil && n != 1 {
		return api.Error{Code: "CONFLICT", Message: "artifact version or upload is unavailable"}
	}
	return err
}

func (s *Store) ArtifactUpload(ctx context.Context, id, tenant, artifact string) (ArtifactUpload, error) {
	u := ArtifactUpload{ID: id, TenantID: tenant}
	err := s.db.QueryRowContext(ctx, s.bind(`SELECT u.version_id,u.group_id,u.size_bytes,u.expires,u.confirmed
		FROM artifact_uploads u JOIN artifact_versions v ON v.id=u.version_id
		WHERE u.id=? AND u.tenant_id=? AND v.artifact_id=?`), id, tenant, artifact).
		Scan(&u.VersionID, &u.Group, &u.Size, &u.Expires, &u.Confirmed)
	return u, err
}

func (s *Store) ConfirmArtifactUpload(ctx context.Context, artifact string, u ArtifactUpload, source string) error {
	return s.transaction(ctx, func(tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, s.bind(`UPDATE artifact_uploads SET confirmed=TRUE
			WHERE id=? AND tenant_id=? AND version_id IN (SELECT id FROM artifact_versions WHERE artifact_id=?)
			AND (confirmed OR expires>?)`), u.ID, u.TenantID, artifact, time.Now().Unix())
		if err != nil {
			return err
		}
		n, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			return api.Error{Code: "UPLOAD_EXPIRED", Message: "Upload expired. Upload the archive again."}
		}
		_, err = tx.ExecContext(ctx, s.bind(`UPDATE artifact_imports SET source=?,created_at=?
			WHERE version_id=? AND idempotency_key=? AND source='archive-pending' AND status='importing'`), source, time.Now().Unix(), u.VersionID, "upload:"+u.ID)
		return err
	})
}

func (s *Store) ExpiredArtifactUploads(ctx context.Context) ([]ArtifactUpload, error) {
	now := time.Now().Unix()
	_, err := s.db.ExecContext(ctx, s.bind(`UPDATE artifact_imports SET status='failed',error='Upload expired'
		WHERE source='archive-pending' AND status='importing' AND EXISTS
		(SELECT 1 FROM artifact_uploads u WHERE 'upload:' || u.id=artifact_imports.idempotency_key AND NOT u.confirmed AND u.expires<=?)`), now)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, s.bind(`SELECT u.id,u.tenant_id,t.namespace FROM artifact_uploads u JOIN tenants t ON t.id=u.tenant_id
		WHERE NOT u.cleaned AND u.expires<=? AND NOT EXISTS
		(SELECT 1 FROM artifact_imports i WHERE i.version_id=u.version_id AND i.idempotency_key='upload:' || u.id AND i.status='importing')`),
		now-60)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var uploads []ArtifactUpload
	for rows.Next() {
		var u ArtifactUpload
		if err := rows.Scan(&u.ID, &u.TenantID, &u.Namespace); err != nil {
			return nil, err
		}
		uploads = append(uploads, u)
	}
	return uploads, rows.Err()
}

func (s *Store) CleanArtifactUpload(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, s.bind("UPDATE artifact_uploads SET cleaned=TRUE WHERE id=?"), id)
	return err
}
