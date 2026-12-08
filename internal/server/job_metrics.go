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
	page, err := s.doJobHistoryMetrics(ctx, user, r.PathValue("uid"), r.URL.Query().Get("after"), r.URL.Query().Get("limit"), r.URL.Query().Get("refresh") == "true")
	if err != nil {
		return err
	}
	return storageResult(w, http.StatusOK, page, nil)
}

// doJobHistoryMetrics serves one page of a job's collected training scalars, shared by the REST
// route and the MCP tool. The caller resolves the group into the context and passes the raw
// encoded cursor and the raw limit, so REST keeps its contract: an explicit limit outside
// 1 to 500 is refused after the job lookup, and only an absent limit takes the 500-point
// default. A live job may advance collection and queue one helper Job; a terminal one reuses
// its persisted state unless force asks for a rescan.
func (s server) doJobHistoryMetrics(ctx context.Context, user api.UserInfo, uid, after, rawLimit string, force bool) (storage.MetricsPage, error) {
	jobs, err := s.db.JobHistory(ctx, user.TenantID, config.Group(ctx).ID, uid)
	if err != nil {
		return storage.MetricsPage{}, err
	}
	if len(jobs) != 1 || jobs[0].Namespace != user.Namespace || jobs[0].Kind != api.KindJob {
		return storage.MetricsPage{}, denied("NOT_FOUND", "job not found")
	}
	limit := 500
	if rawLimit != "" {
		parsed, parseErr := strconv.Atoi(rawLimit)
		if parseErr != nil || parsed < 1 || parsed > 500 {
			return storage.MetricsPage{}, invalid("metrics limit must be between 1 and 500")
		}
		limit = parsed
	}
	var cursor *storage.TFScalar
	if after != "" {
		if len(after) > 2048 {
			return storage.MetricsPage{}, invalid("invalid metrics cursor")
		}
		data, err := base64.RawURLEncoding.DecodeString(after)
		if err != nil || json.Unmarshal(data, &cursor) != nil || cursor == nil ||
			cursor.Tag == "" || len(cursor.Tag) > 128 || strings.ContainsRune(cursor.Tag, 0) {
			return storage.MetricsPage{}, invalid("invalid metrics cursor")
		}
	}
	status := store.MetricComplete
	if jobs[0].RunDirectory != "" {
		if cursor == nil {
			if status, err = s.refreshJobMetrics(ctx, uid, user.Namespace, jobs[0].RunDirectory, jobs[0].Terminal, force); err != nil {
				return storage.MetricsPage{}, err
			}
		} else if _, _, status, err = s.db.JobMetricCursors(ctx, uid); err != nil {
			return storage.MetricsPage{}, err
		}
	}
	points, err := s.db.JobMetrics(ctx, uid, cursor, limit+1)
	if err != nil {
		return storage.MetricsPage{}, err
	}
	page := storage.MetricsPage{Points: points, Collection: status}
	if page.Points == nil {
		page.Points = []storage.TFScalar{}
	}
	if len(points) > limit {
		page.Points = points[:limit]
		last := points[limit-1]
		raw, err := json.Marshal(storage.TFScalar{Tag: last.Tag, Step: last.Step})
		if err != nil {
			return storage.MetricsPage{}, err
		}
		page.Next = base64.RawURLEncoding.EncodeToString(raw)
	}
	return page, nil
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
