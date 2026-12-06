package store

import (
	"context"
	"database/sql"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
)

// uploadKeyPrefix namespaces an upload's idempotency key inside the import rows so the two
// tables correlate. It carries no state: an import's origin column says whether it came from
// an upload.
const uploadKeyPrefix = "upload:"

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
		_, err = tx.ExecContext(ctx, s.bind(`UPDATE artifact_imports SET phase='failed',error='Upload expired'
			WHERE version_id=? AND phase='awaiting_upload' AND EXISTS
			(SELECT 1 FROM artifact_uploads u WHERE '`+uploadKeyPrefix+`' || u.id=artifact_imports.idempotency_key AND NOT u.confirmed AND u.expires<=?)`), u.VersionID, now)
		if err != nil {
			return err
		}
		// A superseded awaiting_upload row is what cancel means on the server: a fresh upload
		// takes the version over instead of refusing until a sweep runs. The retrying group
		// takes the import with it, or the Job would still be created and billed under the
		// group of the upload it replaces.
		result, err = tx.ExecContext(ctx, s.bind(`INSERT INTO artifact_imports
			(version_id,tenant_id,group_id,source,job_uid,idempotency_key,phase,origin,created_at)
			SELECT id,?,?, '', '', ?, 'awaiting_upload', 'upload', ? FROM artifact_versions
			WHERE id=? AND artifact_id=? AND status='private'
			ON CONFLICT (version_id) DO UPDATE SET group_id=excluded.group_id, source='', job_uid='', idempotency_key=excluded.idempotency_key,
				phase='awaiting_upload', origin='upload', error='', recovery_until=0
			WHERE artifact_imports.origin='upload' AND artifact_imports.phase IN ('failed','awaiting_upload')`),
			u.TenantID, u.Group, uploadKeyPrefix+u.ID, now, u.VersionID, artifact)
		if err := uploadChanged(result, err); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, s.bind(`INSERT INTO artifact_uploads
			(id,version_id,tenant_id,group_id,size_bytes,expires) VALUES (?,?,?,?,?,?)`),
			u.ID, u.VersionID, u.TenantID, u.Group, u.Size, u.Expires)
		return err
	})
}

// BeginArchiveRecovery arms the recovery deadline of an importing archive import, unless
// another call armed it first.
func (s *Store) BeginArchiveRecovery(ctx context.Context, imp ArtifactImport, deadline int64) error {
	_, err := s.db.ExecContext(ctx, s.bind(`UPDATE artifact_imports SET recovery_until=?
		WHERE version_id=? AND phase='importing' AND recovery_until=?`), deadline, imp.ID, imp.RecoveryUntil)
	return err
}

// PauseArchiveRecovery stops driving an import whose recovery deadline passed: it leaves the
// importing set until the owner retries.
func (s *Store) PauseArchiveRecovery(ctx context.Context, imp ArtifactImport) error {
	_, err := s.db.ExecContext(ctx, s.bind(`UPDATE artifact_imports SET phase='recovery_paused',recovery_until=0
		WHERE version_id=? AND phase='importing' AND recovery_until=?`), imp.ID, imp.RecoveryUntil)
	return err
}

// ResumeArchiveRecovery puts a paused import back into the importing set.
func (s *Store) ResumeArchiveRecovery(ctx context.Context, tenant, group, versionID string) error {
	result, err := s.db.ExecContext(ctx, s.bind(`UPDATE artifact_imports SET phase='importing',recovery_until=0
		WHERE version_id=? AND tenant_id=? AND group_id=? AND phase='recovery_paused'`), versionID, tenant, group)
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

// ImportState reads the phase, idempotency key and stored failure of a version's import row,
// all empty when the version has none.
func (s *Store) ImportState(ctx context.Context, versionID string) (phase, key, importError string, err error) {
	err = s.db.QueryRowContext(ctx, s.bind(`SELECT phase,idempotency_key,error FROM artifact_imports WHERE version_id=?`), versionID).Scan(&phase, &key, &importError)
	if err == sql.ErrNoRows {
		return "", "", "", nil
	}
	return phase, key, importError, err
}

func (s *Store) ConfirmArtifactUpload(ctx context.Context, artifact string, u ArtifactUpload, source string) error {
	return s.transaction(ctx, func(tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, s.bind(`UPDATE artifact_uploads SET confirmed=TRUE
			WHERE id=? AND tenant_id=? AND version_id IN (SELECT id FROM artifact_versions WHERE artifact_id=?)
			AND (confirmed OR expires>?)`), u.ID, u.TenantID, artifact, time.Now().Unix())
		if err != nil {
			return err
		}
		if n, err := result.RowsAffected(); err != nil {
			return err
		} else if n == 0 {
			return api.Error{Code: "UPLOAD_EXPIRED", Message: "Upload expired. Upload the archive again."}
		}
		result, err = tx.ExecContext(ctx, s.bind(`UPDATE artifact_imports SET source=?,created_at=?,phase='importing'
			WHERE version_id=? AND idempotency_key=? AND phase='awaiting_upload'`), source, time.Now().Unix(), u.VersionID, uploadKeyPrefix+u.ID)
		if err != nil {
			return err
		}
		if n, err := result.RowsAffected(); err != nil {
			return err
		} else if n == 0 {
			// The confirm raced another confirm of the same upload or the row moved on: re-read
			// it in this transaction. Only an import that still carries this upload's key in a
			// live phase is the same confirm; a different key is a superseding upload, and a
			// failed import is not a success.
			var phase, key string
			if err := tx.QueryRowContext(ctx, s.bind(`SELECT phase,idempotency_key FROM artifact_imports WHERE version_id=?`), u.VersionID).
				Scan(&phase, &key); err != nil {
				return err
			}
			switch {
			case key != uploadKeyPrefix+u.ID:
				return api.Error{Code: "CONFLICT", Message: "this upload was superseded by another"}
			case phase == "importing" || phase == "recovery_paused" || phase == "imported":
				return nil
			default:
				return api.Error{Code: "UPLOAD_EXPIRED", Message: "Upload expired. Upload the archive again."}
			}
		}
		return nil
	})
}

func (s *Store) ExpiredArtifactUploads(ctx context.Context) ([]ArtifactUpload, error) {
	now := time.Now().Unix()
	_, err := s.db.ExecContext(ctx, s.bind(`UPDATE artifact_imports SET phase='failed',error='Upload expired'
		WHERE phase='awaiting_upload' AND EXISTS
		(SELECT 1 FROM artifact_uploads u WHERE '`+uploadKeyPrefix+`' || u.id=artifact_imports.idempotency_key AND NOT u.confirmed AND u.expires<=?)`), now)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, s.bind(`SELECT u.id,u.tenant_id,t.namespace FROM artifact_uploads u JOIN tenants t ON t.id=u.tenant_id
		WHERE NOT u.cleaned AND u.expires<=? AND NOT EXISTS
		(SELECT 1 FROM artifact_imports i WHERE i.version_id=u.version_id AND i.idempotency_key='`+uploadKeyPrefix+`' || u.id
			AND i.phase IN ('awaiting_upload','importing','recovery_paused'))`),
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
