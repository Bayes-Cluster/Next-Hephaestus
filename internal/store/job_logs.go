package store

import (
	"bytes"
	"compress/gzip"
	"context"
	"database/sql"
	"io"
)

const JobLogBytes = 256 << 10

func (s *Store) HistoryOwner(ctx context.Context, namespace, uid string) (string, error) {
	var owner string
	err := s.db.QueryRowContext(ctx, s.bind("SELECT owner_uid FROM job_history_owners WHERE namespace=? AND uid=?"), namespace, uid).Scan(&owner)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return owner, err
}

type JobLog struct {
	PodUID, Pod, Container, Reason string
	Previous                       bool
	Truncated                      bool
	Data                           []byte
}

func (s *Store) HasJobLog(ctx context.Context, jobUID, podUID, container string, previous bool) (bool, error) {
	var found bool
	err := s.db.QueryRowContext(ctx, s.bind(`SELECT EXISTS (SELECT 1 FROM job_logs WHERE job_uid=? AND pod_uid=? AND container=? AND previous=?)`), jobUID, podUID, container, previous).Scan(&found)
	return found, err
}

func (s *Store) RecordJobLog(ctx context.Context, jobUID, podUID, pod, container string, previous bool, reason string, data []byte) error {
	truncated := len(data) > JobLogBytes
	if truncated {
		data = data[len(data)-JobLogBytes:]
	}
	var compressed bytes.Buffer
	w := gzip.NewWriter(&compressed)
	if truncated {
		w.Comment = "truncated"
	}
	if _, err := w.Write(data); err != nil {
		return err
	}
	if err := w.Close(); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, s.bind(`INSERT INTO job_logs (job_uid,pod_uid,pod_name,container,previous,reason,data)
	VALUES (?,?,?,?,?,?,?) ON CONFLICT (job_uid,pod_uid,container,previous) DO NOTHING`),
		jobUID, podUID, pod, container, previous, reason, compressed.Bytes())
	return err
}

func (s *Store) JobLogs(ctx context.Context, jobUID, pod string) ([]JobLog, error) {
	rows, err := s.db.QueryContext(ctx, s.bind(`SELECT pod_uid,pod_name,container,previous,reason,data FROM job_logs
	WHERE job_uid=? AND (?='' OR pod_name=?) ORDER BY pod_name,pod_uid,container,previous DESC`), jobUID, pod, pod)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var logs []JobLog
	for rows.Next() {
		var log JobLog
		var compressed []byte
		if err := rows.Scan(&log.PodUID, &log.Pod, &log.Container, &log.Previous, &log.Reason, &compressed); err != nil {
			return nil, err
		}
		r, err := gzip.NewReader(bytes.NewReader(compressed))
		if err != nil {
			return nil, err
		}
		log.Truncated = r.Comment == "truncated"
		log.Data, err = io.ReadAll(io.LimitReader(r, JobLogBytes+1))
		r.Close()
		if err != nil {
			return nil, err
		}
		logs = append(logs, log)
	}
	return logs, rows.Err()
}
