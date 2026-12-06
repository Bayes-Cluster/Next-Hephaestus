package store

import (
	"context"
	"database/sql"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	"k8s.io/utils/ptr"
)

const sourceFields = "name,endpoint,bucket,region,prefix,force_path_style,secret_name"

func scanSource(row scanner) (s api.StorageSource, err error) {
	var pathStyle bool
	err = row.Scan(&s.Name, &s.Endpoint, &s.Bucket, &s.Region, &s.Prefix, &pathStyle, &s.SecretName)
	s.ForcePathStyle = ptr.To(pathStyle)
	return
}

func (s *Store) StorageSource(ctx context.Context, tenant, name string) (api.StorageSource, error) {
	return scanSource(s.db.QueryRowContext(ctx, s.bind("SELECT "+sourceFields+" FROM storage_sources WHERE tenant_id=? AND name=?"), tenant, name))
}

func (s *Store) StorageSources(ctx context.Context, tenant string) ([]api.StorageSource, error) {
	rows, err := s.db.QueryContext(ctx, s.bind("SELECT "+sourceFields+" FROM storage_sources WHERE tenant_id=? ORDER BY name"), tenant)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []api.StorageSource{}
	for rows.Next() {
		item, err := scanSource(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func (s *Store) AddStorageSource(ctx context.Context, tenant string, value api.StorageSource) (bool, error) {
	result, err := s.db.ExecContext(ctx, s.bind("INSERT INTO storage_sources (tenant_id,"+sourceFields+") VALUES (?,?,?,?,?,?,?,?) ON CONFLICT DO NOTHING"),
		tenant, value.Name, value.Endpoint, value.Bucket, value.Region, value.Prefix, ptr.Deref(value.ForcePathStyle, true), value.SecretName)
	return changed(result, err)
}

func (s *Store) DeleteStorageSource(ctx context.Context, tenant, name string) (bool, error) {
	result, err := s.db.ExecContext(ctx, s.bind("DELETE FROM storage_sources WHERE tenant_id=? AND name=?"), tenant, name)
	return changed(result, err)
}

func changed(result sql.Result, err error) (bool, error) {
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	return n != 0, err
}

const exportFields = "id,tenant_id,source_type,source_name,source_uid,source_path,destination,status,attempts,error_message,object_count,bytes_transferred,created_at,updated_at"

func scanExport(row scanner) (v api.DataExport, err error) {
	var created, updated int64
	err = row.Scan(&v.ID, &v.TenantID, &v.SourceType, &v.SourceName, &v.SourceUID, &v.SourcePath, &v.Destination, &v.Status, &v.Attempts, &v.ErrorMessage, &v.ObjectCount, &v.BytesTransferred, &created, &updated)
	v.CreatedAt, v.UpdatedAt = time.Unix(created, 0).UTC(), time.Unix(updated, 0).UTC()
	return
}

func (s *Store) AddExport(ctx context.Context, v api.DataExport) error {
	_, err := s.db.ExecContext(ctx, s.bind("INSERT INTO data_exports ("+exportFields+") VALUES (?,?,?,?,?,?,?,'pending',0,'',0,0,?,?)"),
		v.ID, v.TenantID, v.SourceType, v.SourceName, v.SourceUID, v.SourcePath, v.Destination, v.CreatedAt.Unix(), v.CreatedAt.Unix())
	return err
}

func (s *Store) Export(ctx context.Context, tenant, id string) (api.DataExport, error) {
	return scanExport(s.db.QueryRowContext(ctx, s.bind("SELECT "+exportFields+" FROM data_exports WHERE tenant_id=? AND id=?"), tenant, id))
}

func (s *Store) Exports(ctx context.Context, tenant string) ([]api.DataExport, error) {
	rows, err := s.db.QueryContext(ctx, s.bind("SELECT "+exportFields+" FROM data_exports WHERE tenant_id=? ORDER BY created_at DESC,id"), tenant)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []api.DataExport{}
	for rows.Next() {
		v, err := scanExport(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

func (s *Store) RetryExport(ctx context.Context, tenant, id string) (bool, error) {
	result, err := s.db.ExecContext(ctx, s.bind("UPDATE data_exports SET status='pending',error_message='',object_count=0,bytes_transferred=0,updated_at=? WHERE tenant_id=? AND id=? AND status='failed'"),
		time.Now().Unix(), tenant, id)
	return changed(result, err)
}

// CancelExport marks a queued or running export canceled. A running attempt loses its lease at
// the next renewal, because the renewal refuses to overwrite a row that is no longer running;
// a canceled export never becomes pending again, so retry stays failed-only.
func (s *Store) CancelExport(ctx context.Context, tenant, id string) (bool, error) {
	result, err := s.db.ExecContext(ctx, s.bind("UPDATE data_exports SET status='canceled',updated_at=? WHERE tenant_id=? AND id=? AND status IN ('pending','running')"),
		time.Now().Unix(), tenant, id)
	return changed(result, err)
}

// The attempt number fences completion and cleanup after a worker loses its lease.
func (s *Store) ClaimExport(ctx context.Context, now time.Time, stale time.Duration) (api.DataExport, error) {
	lock := ""
	if s.postgres {
		lock = " FOR UPDATE SKIP LOCKED"
	}
	return scanExport(s.db.QueryRowContext(ctx, s.bind(`UPDATE data_exports SET status='running',attempts=attempts+1,
		error_message='',object_count=0,bytes_transferred=0,updated_at=? WHERE id=(
	SELECT id FROM data_exports WHERE status='pending' OR (status='running' AND updated_at<?) ORDER BY created_at,id LIMIT 1`+lock+`
		) AND (status='pending' OR (status='running' AND updated_at<?)) RETURNING `+exportFields),
		now.Unix(), now.Add(-stale).Unix(), now.Add(-stale).Unix()))
}

func (s *Store) UpdateExport(ctx context.Context, v api.DataExport) (bool, error) {
	result, err := s.db.ExecContext(ctx, s.bind(`UPDATE data_exports SET status=?,error_message=?,object_count=?,bytes_transferred=?,updated_at=?
		WHERE id=? AND tenant_id=? AND attempts=? AND status='running'`),
		v.Status, v.ErrorMessage, v.ObjectCount, v.BytesTransferred, time.Now().Unix(), v.ID, v.TenantID, v.Attempts)
	return changed(result, err)
}
