package server

import (
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	"net/http"
	"slices"
)

func (s server) usage(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	ctx := r.Context()
	quota, err := s.jobs.Observer.GetQuota(ctx, u.Namespace)
	if err != nil {
		return err
	}
	jobs, err := s.jobs.Jobs.ListJobs(ctx, u.Namespace, 0)
	if err != nil {
		return err
	}
	devs, err := s.jobs.DevPods.ListDevPods(ctx, u.Namespace)
	if err != nil {
		return err
	}
	workflows, err := s.jobs.WorkflowService.ListWorkflows(ctx, u.Namespace)
	if err != nil {
		return err
	}
	out := api.UsageSummary{Username: u.Username, Namespace: u.Namespace,
		ClusterQueue: quota.ClusterQueue.Name, Cohort: quota.ClusterQueue.Cohort, Quota: quota, IsolationProfiles: []string{}}
	for _, job := range jobs {
		switch job.Status {
		case "Queued", "Pending", "Running":
			out.ActiveJobs++
		}
	}
	for _, dev := range devs {
		switch dev.Status {
		case "Queued", "Pending", "Running":
			out.ActiveDevPods++
		}
	}
	for _, wf := range workflows {
		switch wf.Status {
		case "Pending", "Running":
			out.ActiveWorkflows++
		}
	}
	for _, f := range s.cfg.Flavors {
		if f.IsolationProfile != "" && !slices.Contains(out.IsolationProfiles, f.IsolationProfile) {
			out.IsolationProfiles = append(out.IsolationProfiles, f.IsolationProfile)
		}
	}
	slices.Sort(out.IsolationProfiles)
	write(w, http.StatusOK, out)
	return nil
}
