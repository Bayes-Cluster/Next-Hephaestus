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
	if len(jobs) != 1 || jobs[0].Namespace != user.Namespace ||
		(jobs[0].Kind != api.KindJob && jobs[0].Kind != api.KindJobSet) {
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
	if after == nil && jobs[0].RunDirectory != "" && s.jobs.Transfers != nil {
		select {
		case browseSlots <- struct{}{}:
			defer func() { <-browseSlots }()
			cursors, revision, err := s.db.JobMetricCursors(ctx, uid)
			if err != nil {
				return err
			}
			scan, cancel := context.WithTimeout(ctx, 20*time.Second)
			batch, err := s.jobs.Transfers.CollectJobMetrics(scan, user.Namespace, jobs[0].RunDirectory, cursors)
			cancel()
			if err == nil {
				if err := s.db.SaveJobMetrics(ctx, uid, revision, batch); err != nil {
					return err
				}
			} else {
				slog.Debug("could not refresh job metrics", "uid", uid, "error", err)
			}
		default:
			// Persisted data remains readable while helpers are busy.
		}
	}
	points, err := s.db.JobMetrics(ctx, uid, after, limit+1)
	if err != nil {
		return err
	}
	page := struct {
		Points []storage.TFScalar `json:"points"`
		Next   string             `json:"next,omitempty"`
	}{Points: points}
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
