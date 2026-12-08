package server

import (
	"net/http"

	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
)

func (s server) registerMetrics(mux *routes) {
	mux.HandleFunc("GET /api/v1/devpods/{name}/metrics", s.protect(accessActive, s.devPodMetrics))
	mux.HandleFunc("GET /api/v1/jobs/{name}/metrics", s.protect(accessActive, s.jobMetrics))
}

func (s server) devPodMetrics(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	out, err := s.jobs.Observer.DevPodMetrics(r.Context(), u.Namespace, r.PathValue("name"))
	if err == nil {
		write(w, http.StatusOK, out)
	}
	return err
}

func (s server) jobMetrics(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	out, err := s.jobs.Observer.JobMetrics(api.WithExpectedJobUID(r.Context(), r.URL.Query().Get("uid")), u.Namespace, r.PathValue("name"))
	if err == nil {
		write(w, http.StatusOK, out)
	}
	return err
}
