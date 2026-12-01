package server

import (
	"context"
	"net/http"

	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
)

func mutateTenantStorage[T any](ctx context.Context, s server, namespace string, run func() (T, error)) (T, error) {
	if s.db == nil {
		return run()
	}
	var out T
	err := s.db.WithTenantStorageLock(ctx, namespace, func() error {
		var err error
		out, err = run()
		return err
	})
	return out, err
}

func (s server) listVolumes(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	volumes, err := s.jobs.Storage.ListVolumes(r.Context(), u.Namespace)
	if err == nil {
		write(w, http.StatusOK, volumes)
	}
	return err
}

func (s server) createVolume(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	var req api.CreateVolumeRequest
	if err := readRequest(w, r, 64<<10, &req); err != nil {
		return err
	}
	volume, err := mutateTenantStorage(r.Context(), s, u.Namespace, func() (api.VolumeInfo, error) {
		return s.jobs.Storage.CreateVolume(r.Context(), u.Namespace, req)
	})
	if err == nil {
		write(w, http.StatusCreated, volume)
	}
	return err
}

func (s server) resizeVolume(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	var req api.ResizeVolumeRequest
	if err := readRequest(w, r, 64<<10, &req); err != nil {
		return err
	}
	volume, err := mutateTenantStorage(r.Context(), s, u.Namespace, func() (api.VolumeInfo, error) {
		return s.jobs.Storage.ResizeVolume(r.Context(), u.Namespace, r.PathValue("name"), req)
	})
	if err == nil {
		write(w, http.StatusOK, volume)
	}
	return err
}

func (s server) deleteVolume(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	_, err := mutateTenantStorage(r.Context(), s, u.Namespace, func() (struct{}, error) {
		return struct{}{}, s.jobs.Storage.DeleteVolume(r.Context(), u.Namespace, r.PathValue("name"))
	})
	if err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}
