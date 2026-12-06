package server

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/storage"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
)

func (s server) withBrowseBudget(next handler) handler {
	return func(w http.ResponseWriter, r *http.Request, u api.UserInfo, token string) error {
		select {
		case s.browseSlots <- struct{}{}:
			defer func() { <-s.browseSlots }()
		default:
			return denied("UNAVAILABLE", "file browsing is busy")
		}
		ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
		defer cancel()
		err := next(w, r.WithContext(ctx), u, token)
		if err != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return denied("UNAVAILABLE", "file browsing timed out")
		}
		return err
	}
}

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
	// The group scope decides which configured datasets the listing names. A platform
	// administrator outside every group has none, and reads pending versions through the
	// administrator read; an administrator who belongs to a group keeps that group's scope.
	ctx := r.Context()
	if u.Role != "admin" {
		var err error
		if ctx, err = s.groupRequest(r, u); err != nil {
			return err
		}
	} else if grouped, err := s.groupRequest(r, u); err == nil {
		ctx = grouped
	} else {
		var detail api.Error
		if !errors.As(err, &detail) || detail.Code != "NOT_FOUND" {
			return err
		}
	}
	id := r.PathValue("id")
	v, err := s.db.ReadableArtifactVersion(ctx, u.TenantID, id, u.Role == "admin")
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
	// An approved version reads the shared public claim, which every namespace mounts; the data
	// of a version that is not approved sits in its creator's private claim, so a member or an
	// administrator browsing another tenant's version reads there.
	namespace := u.Namespace
	if v.Status != "approved" {
		if namespace, err = s.db.ArtifactCreatorNamespace(ctx, id); err != nil {
			return err
		}
	}
	p, preview, offset, err := browseQuery(r)
	if err != nil {
		return err
	}
	out, err := s.jobs.Transfers.BrowseArtifact(ctx, namespace, v, p, preview, offset)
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
