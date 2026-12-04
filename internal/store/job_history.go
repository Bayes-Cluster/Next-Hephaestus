package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
)

func (s *Store) RecordJob(ctx context.Context, job api.JobRecord) error {
	body, err := json.Marshal(job)
	if err != nil {
		return err
	}
	return s.transaction(ctx, func(tx *sql.Tx) error {
		if err := s.guardGroupReference(ctx, tx, job.Group); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, s.bind(`INSERT INTO job_history
		(uid, tenant_id, group_id, created_at, terminal, revision, body)
		VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (uid) DO UPDATE SET uid=job_history.uid`),
			job.UID, job.TenantID, job.Group, job.CreatedAt.UnixNano(), job.Terminal, "", string(body))
		if err != nil {
			return err
		}
		var stored []byte
		if err := tx.QueryRowContext(ctx, s.bind("SELECT body FROM job_history WHERE uid=?"), job.UID).Scan(&stored); err != nil {
			return err
		}
		var old api.JobRecord
		if err := json.Unmarshal(stored, &old); err != nil {
			return err
		}
		if old.TenantID != job.TenantID || old.Group != job.Group {
			return nil
		}
		job = mergeJobHistory(old, job)
		body, err := json.Marshal(job)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, s.bind("UPDATE job_history SET terminal=?,body=? WHERE uid=?"), job.Terminal, string(body), job.UID)
		return err
	})
}

func mergeJobHistory(old, next api.JobRecord) api.JobRecord {
	priority := func(j api.JobRecord) int {
		if !j.Terminal {
			return 0
		}
		if j.Status == "Deleted" {
			return 1
		}
		return 2
	}
	if priority(old) > priority(next) || priority(old) == 2 ||
		priority(old) == priority(next) && (!old.InitialSnapshot && next.InitialSnapshot ||
			old.InitialSnapshot == next.InitialSnapshot && old.ObservedAt.After(next.ObservedAt)) {
		old, next = next, old
	}
	if next.DeletedAt == nil || old.DeletedAt != nil && old.DeletedAt.Before(*next.DeletedAt) {
		next.DeletedAt = old.DeletedAt
	}
	if next.ExitCode == nil {
		next.ExitCode = old.ExitCode
	}
	if next.StartedAt == nil {
		next.StartedAt = old.StartedAt
	}
	if old.LastStoppedAt != nil && (next.LastStoppedAt == nil || old.LastStoppedAt.After(*next.LastStoppedAt)) {
		next.LastStoppedAt, next.LastStopReason = old.LastStoppedAt, old.LastStopReason
	}
	if next.RunDirectory == "" {
		next.RunDirectory = old.RunDirectory
	}
	if next.Status == old.Status {
		if next.Reason == "" {
			next.Reason = old.Reason
		}
		if next.FinishedAt == nil {
			next.FinishedAt = old.FinishedAt
		}
	}
	return next
}

func (s *Store) JobHistory(ctx context.Context, tenantID, group, uid string) ([]api.JobRecord, error) {
	query := `SELECT h.body, (
		SELECT e.exit_code FROM job_history_exits e
		WHERE e.owner_uid=h.uid OR e.owner_uid IN
			(SELECT o.uid FROM job_history_owners o WHERE o.namespace=e.namespace AND o.owner_uid=h.uid)
		ORDER BY CASE WHEN e.exit_code=0 THEN 1 ELSE 0 END, e.uid LIMIT 1
	), EXISTS (
		SELECT 1 FROM job_history_exits e WHERE e.exit_code=0 AND
		(e.owner_uid=h.uid OR e.owner_uid IN
			(SELECT o.uid FROM job_history_owners o WHERE o.namespace=e.namespace AND o.owner_uid=h.uid))
	), (SELECT MIN(s.started_at) FROM job_history_starts s JOIN job_history_owners o ON o.uid=s.uid
		WHERE o.owner_uid=h.uid)
	FROM job_history h WHERE tenant_id=? AND group_id=?`
	args := []any{tenantID, group}
	if uid != "" {
		query += " AND uid=?"
		args = append(args, uid)
	}
	rows, err := s.db.QueryContext(ctx, s.bind(query+" ORDER BY created_at DESC, uid DESC"), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	jobs := []api.JobRecord{}
	for rows.Next() {
		var body []byte
		var job api.JobRecord
		var exit sql.NullInt32
		var cleanExit bool
		var started sql.NullInt64
		if err := rows.Scan(&body, &exit, &cleanExit, &started); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(body, &job); err != nil {
			return nil, err
		}
		if job.ExitCode == nil && job.Terminal {
			if job.Status == "Succeeded" && cleanExit {
				code := int32(0)
				job.ExitCode = &code
			} else if job.Status != "Succeeded" && exit.Valid {
				job.ExitCode = &exit.Int32
			}
		}
		if job.StartedAt == nil && started.Valid && job.Kind == api.KindJobSet {
			stamp := time.Unix(0, started.Int64).UTC()
			job.StartedAt = &stamp
		}
		jobs = append(jobs, job)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	for i := range jobs {
		if err := s.readPodHistoryEvidence(ctx, &jobs[i]); err != nil {
			return nil, err
		}
	}
	return jobs, nil
}

func (s *Store) readPodHistoryEvidence(ctx context.Context, job *api.JobRecord) error {
	if job.Kind == api.KindDevPod {
		job.ExitCode = nil
	}
	if !job.Terminal && !(job.Kind == api.KindDevPod && job.Status == "Stopped") {
		return nil
	}
	rows, err := s.db.QueryContext(ctx, s.bind(`SELECT e.created_at,e.exit_code FROM job_history_pod_evidence e
	WHERE e.namespace=? AND (? OR e.uid=?) AND (e.owner_uid=? OR e.owner_uid=? OR e.owner_uid IN
		(SELECT uid FROM job_history_owners WHERE namespace=? AND owner_uid=?))
	ORDER BY e.created_at DESC,e.uid DESC`), job.Namespace, job.Kind != api.KindDevPod, job.StoppedPodUID, job.UID, job.PodOwnerKey, job.Namespace, job.UID)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var created int64
		var code sql.NullInt32
		if err := rows.Scan(&created, &code); err != nil {
			return err
		}
		if job.Kind == api.KindDevPod && (job.StartedAt == nil || created < job.StartedAt.UnixNano()) {
			break
		}
		if code.Valid && (job.Status != "Succeeded" || code.Int32 == 0) {
			if job.ExitCode == nil {
				job.ExitCode = &code.Int32
			}
			break
		}
		if !code.Valid {
			job.ExitUnavailableReason = "PodTerminationStatusUnavailable"
			if job.Kind == api.KindDevPod {
				break
			}
		}
	}
	if job.ExitCode != nil {
		job.ExitUnavailableReason = ""
	} else if job.ExitUnavailableReason == "" {
		job.ExitUnavailableReason = "ExitEvidenceUnavailable"
	}
	return rows.Err()
}

func (s *Store) RecordHistoryPodEvidence(ctx context.Context, namespace, uid, owner string, created time.Time, code *int32) error {
	var exit any
	if code != nil {
		exit = *code
	}
	_, err := s.db.ExecContext(ctx, s.bind(`INSERT INTO job_history_pod_evidence (uid,namespace,owner_uid,created_at,exit_code)
	VALUES (?,?,?,?,?) ON CONFLICT (uid) DO UPDATE SET exit_code=excluded.exit_code
	WHERE job_history_pod_evidence.exit_code IS NULL AND excluded.exit_code IS NOT NULL`), uid, namespace, owner, created.UnixNano(), exit)
	return err
}

func (s *Store) RecordHistoryStart(ctx context.Context, uid string, started time.Time) error {
	_, err := s.db.ExecContext(ctx, s.bind(`INSERT INTO job_history_starts (uid,started_at)
	VALUES (?,?) ON CONFLICT (uid) DO UPDATE SET started_at=excluded.started_at
	WHERE excluded.started_at<job_history_starts.started_at`), uid, started.UnixNano())
	return err
}

func (s *Store) RecordHistoryOwner(ctx context.Context, namespace, uid, owner string) error {
	_, err := s.db.ExecContext(ctx, s.bind(`INSERT INTO job_history_owners (uid,namespace,owner_uid)
		VALUES (?,?,?) ON CONFLICT (uid) DO NOTHING`), uid, namespace, owner)
	return err
}

func (s *Store) RecordHistoryExit(ctx context.Context, namespace, uid, owner string, code int32) error {
	_, err := s.db.ExecContext(ctx, s.bind(`INSERT INTO job_history_exits (uid,namespace,owner_uid,exit_code)
		VALUES (?,?,?,?) ON CONFLICT (uid) DO NOTHING`), uid, namespace, owner, code)
	return err
}
