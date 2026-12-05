package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"errors"
	"strconv"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/storage"
)

const jobMetricLimit = 10000

// States of terminal metric collection, persisted next to the scan cursors: a scan that
// reached the end of every file is complete, one that stopped early is pending, and one
// that could not run is failed.
const (
	MetricComplete = "complete"
	MetricPending  = "pending"
	MetricFailed   = "failed"
)

func (s *Store) JobMetricCursors(ctx context.Context, uid string) (map[string]storage.MetricCursor, int64, string, error) {
	var body, status string
	var revision int64
	err := s.db.QueryRowContext(ctx, s.bind("SELECT revision,body,status FROM job_metric_cursors WHERE job_uid=?"), uid).Scan(&revision, &body, &status)
	if errors.Is(err, sql.ErrNoRows) {
		// Nothing has been collected yet, so points may still arrive.
		return nil, 0, MetricPending, nil
	}
	if err != nil {
		return nil, 0, "", err
	}
	var cursors map[string]storage.MetricCursor
	err = json.Unmarshal([]byte(body), &cursors)
	return cursors, revision, status, err
}

// SaveJobMetrics stores one scan's cursors, points and collection status, reporting
// whether the write won: a save against a revision another request already replaced
// writes nothing and returns false.
func (s *Store) SaveJobMetrics(ctx context.Context, uid string, revision int64, batch storage.MetricBatch, status string) (bool, error) {
	body, err := json.Marshal(batch.Cursors)
	if err != nil {
		return false, err
	}
	won := false
	err = s.transaction(ctx, func(tx *sql.Tx) error {
		if revision == 0 {
			if _, err := tx.ExecContext(ctx, s.bind(`INSERT INTO job_metric_cursors (job_uid,revision,body,status)
				VALUES (?,0,'null',?) ON CONFLICT (job_uid) DO NOTHING`), uid, status); err != nil {
				return err
			}
		}
		result, err := tx.ExecContext(ctx, s.bind(`UPDATE job_metric_cursors SET revision=?,body=?,status=?
			WHERE job_uid=? AND revision=?`), revision+1, string(body), status, uid, revision)
		if err != nil {
			return err
		}
		changed, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if changed == 0 {
			return nil
		}
		for _, point := range batch.Points {
			hash := sha256.Sum256([]byte(strconv.FormatInt(point.Step, 10) + "/" + point.Tag))
			rank := int64(binary.BigEndian.Uint64(hash[:8]))
			_, err := tx.ExecContext(ctx, s.bind(`INSERT INTO job_metrics (job_uid,tag,step,wall_time,value,rank)
				VALUES (?,?,?,?,?,?) ON CONFLICT (job_uid,tag,step) DO UPDATE
				SET wall_time=excluded.wall_time,value=excluded.value
				WHERE excluded.wall_time>=job_metrics.wall_time`), uid, point.Tag, point.Step, point.WallTime, point.Value, rank)
			if err != nil {
				return err
			}
		}
		// A stable rank keeps sampling independent of ingest order and retries.
		_, err = tx.ExecContext(ctx, s.bind(`DELETE FROM job_metrics WHERE job_uid=? AND (tag,step) IN (
			SELECT tag,step FROM job_metrics WHERE job_uid=? ORDER BY rank,tag,step LIMIT ? OFFSET ?
		)`), uid, uid, len(batch.Points), jobMetricLimit)
		if err != nil {
			return err
		}
		won = true
		return nil
	})
	return won, err
}

// SaveJobMetricStatus records a scan that produced no batch, keeping the cursors so a
// later scan continues where the last successful one stopped. It reports whether the
// write won, like SaveJobMetrics.
func (s *Store) SaveJobMetricStatus(ctx context.Context, uid string, revision int64, status string) (bool, error) {
	won := false
	err := s.transaction(ctx, func(tx *sql.Tx) error {
		if revision == 0 {
			if _, err := tx.ExecContext(ctx, s.bind(`INSERT INTO job_metric_cursors (job_uid,revision,body,status)
				VALUES (?,0,'null',?) ON CONFLICT (job_uid) DO NOTHING`), uid, status); err != nil {
				return err
			}
		}
		result, err := tx.ExecContext(ctx, s.bind(`UPDATE job_metric_cursors SET revision=?,status=?
			WHERE job_uid=? AND revision=?`), revision+1, status, uid, revision)
		if err != nil {
			return err
		}
		changed, err := result.RowsAffected()
		if err != nil {
			return err
		}
		won = changed != 0
		return nil
	})
	return won, err
}

func (s *Store) JobMetrics(ctx context.Context, uid string, after *storage.TFScalar, limit int) ([]storage.TFScalar, error) {
	query := "SELECT tag,step,wall_time,value FROM job_metrics WHERE job_uid=?"
	args := []any{uid}
	if after != nil {
		query += " AND (tag,step)>(?,?)"
		args = append(args, after.Tag, after.Step)
	}
	args = append(args, limit)
	rows, err := s.db.QueryContext(ctx, s.bind(query+" ORDER BY tag,step LIMIT ?"), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	points := []storage.TFScalar{}
	for rows.Next() {
		var point storage.TFScalar
		if err := rows.Scan(&point.Tag, &point.Step, &point.WallTime, &point.Value); err != nil {
			return nil, err
		}
		points = append(points, point)
	}
	return points, rows.Err()
}
