package server

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"slices"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/store"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
)

func (s server) usage(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	ctx, err := s.groupRequest(r, u)
	if err != nil {
		return err
	}
	out, err := s.doUsage(ctx, u)
	return storageResult(w, http.StatusOK, out, err)
}

func (s server) doUsage(ctx context.Context, u api.UserInfo) (api.UsageSummary, error) {
	group := config.Group(ctx).ID
	quota, err := s.jobs.Observer.GetQuota(ctx, u.Namespace, group)
	if err != nil {
		return *new(api.UsageSummary), err
	}
	jobs, err := s.jobs.Jobs.ListJobs(ctx, u.Namespace, api.JobListOptions{})
	if err != nil {
		return *new(api.UsageSummary), err
	}
	devs, err := s.jobs.DevPods.ListDevPods(ctx, u.Namespace)
	if err != nil {
		return *new(api.UsageSummary), err
	}
	workflows, err := s.jobs.WorkflowService.ListWorkflows(ctx, u.Namespace)
	if err != nil {
		return *new(api.UsageSummary), err
	}
	out := api.UsageSummary{Username: u.Username, Namespace: u.Namespace,
		ClusterQueue: quota.ClusterQueue.Name, Cohort: quota.ClusterQueue.Cohort, Quota: quota, IsolationProfiles: []string{}}
	// Legacy ownership was fixed at migration time and survives default group changes.
	var legacyGroup string
	if slices.ContainsFunc(jobs, func(j api.JobInfo) bool { return j.Group == "" }) ||
		slices.ContainsFunc(devs, func(d api.DevPodInfo) bool { return d.Group == "" }) ||
		slices.ContainsFunc(workflows, func(w api.WorkflowInfo) bool { return w.Group == "" }) {
		_, legacyGroup, err = s.db.LegacyWorkloadGroup(ctx, u.Namespace)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return api.UsageSummary{}, err
		}
	}
	inGroup := func(owner string) bool {
		if owner == "" {
			owner = legacyGroup
		}
		return owner == group
	}
	for _, job := range jobs {
		if !inGroup(job.Group) {
			continue
		}
		switch job.Status {
		case "Queued", "Pending", "Running":
			out.ActiveJobs++
		}
	}
	for _, dev := range devs {
		if !inGroup(dev.Group) {
			continue
		}
		switch dev.Status {
		case "Queued", "Pending", "Running":
			out.ActiveDevPods++
		}
	}
	for _, wf := range workflows {
		if !inGroup(wf.Group) {
			continue
		}
		switch wf.Status {
		case "Pending", "Running", "Terminating":
			// Terminating workflows still run pods until the executor drains them.
			out.ActiveWorkflows++
		}
	}
	catalog, err := store.ResolveCatalog(ctx, s.db, s.cfg)
	if err != nil {
		return api.UsageSummary{}, err
	}
	for _, f := range catalog.Flavors {
		if f.IsolationProfile != "" && !slices.Contains(out.IsolationProfiles, f.IsolationProfile) {
			out.IsolationProfiles = append(out.IsolationProfiles, f.IsolationProfile)
		}
	}
	slices.Sort(out.IsolationProfiles)
	return out, nil
}
