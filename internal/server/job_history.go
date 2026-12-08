package server

import (
	"cmp"
	"context"
	"encoding/base64"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	"k8s.io/utils/ptr"
)

func (s server) jobsWithHistory(ctx context.Context, user api.UserInfo, options api.JobListOptions) ([]api.JobInfo, error) {
	groups, err := s.db.GroupsForTenant(ctx, user.TenantID)
	if err != nil {
		return nil, err
	}
	live, err := s.jobs.Jobs.ListJobs(ctx, user.Namespace, api.JobListOptions{})
	if err != nil {
		return nil, err
	}
	allowed := make(map[string]bool, len(groups))
	for _, group := range groups {
		if options.Group == "" || options.Group == group.ID {
			allowed[group.ID] = true
		}
	}
	if options.Group != "" && !allowed[options.Group] {
		return nil, denied("NOT_FOUND", "group not found")
	}
	live = slices.DeleteFunc(live, func(job api.JobInfo) bool {
		return (job.Group != "" || options.Group != "") && !allowed[job.Group]
	})
	byUID := make(map[string]int, len(live))
	for i, job := range live {
		if job.UID != "" {
			byUID[job.UID] = i
		}
	}
	for _, group := range groups {
		if !allowed[group.ID] {
			continue
		}
		records, err := s.db.JobHistory(ctx, user.TenantID, group.ID, "")
		if err != nil {
			return nil, err
		}
		for _, record := range records {
			if record.Kind != api.KindJob {
				continue
			}
			i, present := byUID[record.UID]
			if !present {
				if !record.Terminal && record.DeletedAt == nil {
					continue
				}
				replicas := ptr.To(int32(1))
				if record.CloneConfig != nil && record.CloneConfig.Replicas != nil {
					replicas = record.CloneConfig.Replicas
				}
				i = len(live)
				live = append(live, api.JobInfo{
					Name: record.Name, UID: record.UID, Kind: record.Kind, Flavor: record.Flavor,
					Status: record.Status, CreatedAt: &record.CreatedAt, Historical: true, Pods: []api.PodStatusInfo{},
					Replicas: replicas, CloneConfig: record.CloneConfig,
				})
			}
			job := &live[i]
			job.Group, job.StartedAt = record.Group, record.StartedAt
			if !present || (record.Terminal && strings.EqualFold(job.Status, record.Status)) {
				job.ExitCode, job.FinishedAt, job.Reason = record.ExitCode, record.FinishedAt, record.Reason
			}
		}
	}
	live = slices.DeleteFunc(live, func(job api.JobInfo) bool {
		return options.Status != "" && !strings.EqualFold(options.Status, job.Status)
	})
	created := func(job api.JobInfo) time.Time {
		if job.CreatedAt != nil {
			return *job.CreatedAt
		}
		return time.Time{}
	}
	order := func(a, b api.JobInfo) int {
		return cmp.Or(created(b).Compare(created(a)), cmp.Compare(a.UID, b.UID))
	}
	slices.SortFunc(live, order)
	if options.After != "" {
		raw, err := base64.RawURLEncoding.DecodeString(options.After)
		stamp, uid, valid := strings.Cut(string(raw), "/")
		at, parseErr := time.Parse(time.RFC3339Nano, stamp)
		if err != nil || !valid || parseErr != nil {
			return nil, invalid("invalid job cursor")
		}
		anchor := api.JobInfo{CreatedAt: &at, UID: uid}
		live = slices.DeleteFunc(live, func(job api.JobInfo) bool { return order(job, anchor) <= 0 })
	}
	if options.Limit > 0 && options.Limit < len(live) {
		live = live[:options.Limit]
	}
	for i := range live {
		live[i].Cursor = base64.RawURLEncoding.EncodeToString([]byte(created(live[i]).UTC().Format(time.RFC3339Nano) + "/" + live[i].UID))
	}
	return live, nil
}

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
