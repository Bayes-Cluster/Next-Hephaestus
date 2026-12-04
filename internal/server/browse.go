package server

import (
	"database/sql"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/storage"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
)

func browseQuery(r *http.Request) (string, bool, int, error) {
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return "", false, 0, invalid("invalid browse query")
	}
	p := q.Get("path")
	mode := q.Get("preview")
	if mode != "" && mode != "true" && mode != "false" {
		return "", false, 0, invalid("preview must be true or false")
	}
	offset := 0
	if value := q.Get("offset"); value != "" {
		n, err := strconv.Atoi(value)
		if err != nil {
			return "", false, 0, invalid("invalid browse offset")
		}
		offset = n
	}
	return p, mode == "true", offset, storage.ValidateBrowse(p, mode == "true", offset)
}

func (s server) browseArtifact(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	ctx, err := s.groupRequest(r, u)
	if err != nil {
		return err
	}
	id := r.PathValue("id")
	v, err := s.db.ReadableArtifactVersion(ctx, u.TenantID, id)
	if errors.Is(err, sql.ErrNoRows) && strings.HasPrefix(id, "static-") {
		for _, a := range s.jobs.Transfers.StaticArtifacts(ctx) {
			if a.Versions[0].ID == id {
				v, err = a.Versions[0], nil
				break
			}
		}
	}
	if err != nil {
		return err
	}
	p, preview, offset, err := browseQuery(r)
	if err != nil {
		return err
	}
	out, err := s.jobs.Transfers.BrowseArtifact(ctx, u.Namespace, v, p, preview, offset)
	return storageResult(w, http.StatusOK, out, err)
}

func (s server) browseJob(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	ctx, err := s.groupRequest(r, u)
	if err != nil {
		return err
	}
	jobs, err := s.db.JobHistory(ctx, u.TenantID, config.Group(ctx).ID, r.PathValue("uid"))
	if err != nil {
		return err
	}
	if len(jobs) != 1 || jobs[0].Namespace != u.Namespace {
		return denied("NOT_FOUND", "job not found")
	}
	p, preview, offset, err := browseQuery(r)
	if err != nil {
		return err
	}
	out, err := s.jobs.Transfers.BrowseRun(ctx, u.Namespace, jobs[0].RunDirectory, p, preview, offset)
	return storageResult(w, http.StatusOK, out, err)
}
