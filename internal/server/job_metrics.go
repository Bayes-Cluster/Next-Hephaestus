package server

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/storage"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/store"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
)

func (s server) jobHistoryMetrics(w http.ResponseWriter, r *http.Request, user api.UserInfo, _ string) error {
	ctx, err := s.groupRequest(r, user)
	if err != nil {
		return err
	}
	uid := r.PathValue("uid")
	jobs, err := s.db.JobHistory(ctx, user.TenantID, config.Group(ctx).ID, uid)
	if err != nil {
		return err
	}
	if len(jobs) != 1 || jobs[0].Namespace != user.Namespace || jobs[0].Kind != api.KindJob {
		return denied("NOT_FOUND", "job not found")
	}
	limit := 500
	if raw := r.URL.Query().Get("limit"); raw != "" {
		limit, err = strconv.Atoi(raw)
		if err != nil || limit < 1 || limit > 500 {
			return invalid("metrics limit must be between 1 and 500")
		}
	}
	var after *storage.TFScalar
	if raw := r.URL.Query().Get("after"); raw != "" {
		if len(raw) > 2048 {
			return invalid("invalid metrics cursor")
		}
		data, err := base64.RawURLEncoding.DecodeString(raw)
		if err != nil || json.Unmarshal(data, &after) != nil || after == nil ||
			after.Tag == "" || len(after.Tag) > 128 || strings.ContainsRune(after.Tag, 0) {
			return invalid("invalid metrics cursor")
		}
	}
	status := store.MetricComplete
	if jobs[0].RunDirectory != "" {
		if after == nil {
			refresh := r.URL.Query().Get("refresh") == "true"
			if status, err = s.refreshJobMetrics(ctx, uid, user.Namespace, jobs[0].RunDirectory, jobs[0].Terminal, refresh); err != nil {
				return err
			}
		} else if _, _, status, err = s.db.JobMetricCursors(ctx, uid); err != nil {
			return err
		}
	}
	points, err := s.db.JobMetrics(ctx, uid, after, limit+1)
	if err != nil {
		return err
	}
	page := struct {
		Points     []storage.TFScalar `json:"points"`
		Next       string             `json:"next,omitempty"`
		Collection string             `json:"collection"`
	}{Points: points, Collection: status}
	if len(points) > limit {
		page.Points = points[:limit]
		last := points[limit-1]
		raw, err := json.Marshal(storage.TFScalar{Tag: last.Tag, Step: last.Step})
		if err != nil {
			return err
		}
		page.Next = base64.RawURLEncoding.EncodeToString(raw)
	}
	return storageResult(w, http.StatusOK, page, nil)
}

// metricCollector scans a run directory for new metric points. *k8s.Transfers implements
// it; tests substitute a scripted collector because the fake clientset cannot serve logs
// with real helper output.
type metricCollector interface {
	CollectJobMetrics(ctx context.Context, ns, dir string, cursors map[string]storage.MetricCursor, allowance int) (storage.MetricBatch, error)
}

// refreshJobMetrics advances metric collection for one request. A live job scans once with
// a small per-file allowance; a terminal job advances up to three scans under one deadline
// with a batch-filling allowance, so a finished run converges in a single visit. A terminal
// job whose persisted status is complete has nothing left to collect — its run directory is
// frozen — so scans stop until `force` asks for a rescan. A failed status keeps rescanning:
// it can come from a transient helper outage. Every scan waits for a free metric slot; with
// none free the persisted data and its status are served.
func (s server) refreshJobMetrics(ctx context.Context, uid, namespace, dir string, terminal, force bool) (string, error) {
	allowance, scans, deadline := 16, 1, time.Now().Add(20*time.Second)
	if terminal {
		allowance, scans, deadline = 256, 3, time.Now().Add(30*time.Second)
	}
	cursors, revision, status, err := s.db.JobMetricCursors(ctx, uid)
	if err != nil {
		return "", err
	}
	if terminal && status == store.MetricComplete && !force {
		return status, nil
	}
	for range scans {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			break
		}
		select {
		case s.metricSlots <- struct{}{}:
		default:
			return status, nil
		}
		scan, cancel := context.WithTimeout(ctx, min(20*time.Second, remaining))
		batch, err := s.collector.CollectJobMetrics(scan, namespace, dir, cursors, allowance)
		cancel()
		<-s.metricSlots
		if err != nil {
			// Persisted points stay readable while the helper is unavailable.
			slog.Debug("could not refresh job metrics", "uid", uid, "error", err)
			won, err := s.db.SaveJobMetricStatus(ctx, uid, revision, store.MetricFailed)
			if err != nil {
				return "", err
			}
			if !won {
				// A concurrent request won the revision; only its persisted status is true.
				if _, _, status, err = s.db.JobMetricCursors(ctx, uid); err != nil {
					return "", err
				}
			} else {
				status = store.MetricFailed
			}
			return status, nil
		}
		status = store.MetricPending
		if !batch.More {
			status = store.MetricComplete
		}
		if batch.Stalled && terminal {
			// The scan found data it cannot collect and made no progress: further helper
			// Jobs would stall the same way, so report failed and stop.
			status = store.MetricFailed
		}
		won, err := s.db.SaveJobMetrics(ctx, uid, revision, batch, status)
		if err != nil {
			return "", err
		}
		if !won {
			// A concurrent request saved first: continue from the winning cursors and
			// never report a status that is not persisted.
			if cursors, revision, status, err = s.db.JobMetricCursors(ctx, uid); err != nil {
				return "", err
			}
			continue
		}
		if status != store.MetricPending {
			return status, nil
		}
		cursors, revision = batch.Cursors, revision+1
	}
	return status, nil
}
