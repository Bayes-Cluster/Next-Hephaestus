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

func (s *Store) JobMetricCursors(ctx context.Context, uid string) (map[string]storage.MetricCursor, int64, error) {
	var body string
	var revision int64
	err := s.db.QueryRowContext(ctx, s.bind("SELECT revision,body FROM job_metric_cursors WHERE job_uid=?"), uid).Scan(&revision, &body)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, 0, nil
	}
	if err != nil {
		return nil, 0, err
	}
	var cursors map[string]storage.MetricCursor
	err = json.Unmarshal([]byte(body), &cursors)
	return cursors, revision, err
}

func (s *Store) SaveJobMetrics(ctx context.Context, uid string, revision int64, batch storage.MetricBatch) error {
	body, err := json.Marshal(batch.Cursors)
	if err != nil {
		return err
	}
	return s.transaction(ctx, func(tx *sql.Tx) error {
		if revision == 0 {
			if _, err := tx.ExecContext(ctx, s.bind(`INSERT INTO job_metric_cursors (job_uid,revision,body)
				VALUES (?,0,'null') ON CONFLICT (job_uid) DO NOTHING`), uid); err != nil {
				return err
			}
		}
		result, err := tx.ExecContext(ctx, s.bind(`UPDATE job_metric_cursors SET revision=?,body=?
			WHERE job_uid=? AND revision=?`), revision+1, string(body), uid, revision)
		if err != nil {
			return err
		}
		if changed, err := result.RowsAffected(); err != nil || changed == 0 {
			return err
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
		return err
	})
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
