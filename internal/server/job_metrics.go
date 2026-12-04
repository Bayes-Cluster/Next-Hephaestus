package server

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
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
	if jobs[0].RunDirectory != "" && s.jobs.Transfers != nil {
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
	points, err := s.db.JobMetrics(ctx, uid)
	return storageResult(w, http.StatusOK, points, err)
}
