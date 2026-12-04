package server

import (
	"net/http"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
)

func (s server) jobHistory(w http.ResponseWriter, r *http.Request, user api.UserInfo, _ string) error {
	ctx, err := s.groupRequest(r, user)
	if err != nil {
		return err
	}
	uid := r.PathValue("uid")
	jobs, err := s.db.JobHistory(ctx, user.TenantID, config.Group(ctx).ID, uid)
	if err != nil {
		return err
	}
	if uid == "" {
		return storageResult(w, http.StatusOK, jobs, nil)
	}
	if len(jobs) == 0 {
		return denied("NOT_FOUND", "job not found")
	}
	return storageResult(w, http.StatusOK, jobs[0], nil)
}
