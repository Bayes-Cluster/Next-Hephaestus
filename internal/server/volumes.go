package server

import (
	"context"
	"net/http"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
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

// storageClasses lists the StorageClasses a tenant may create a volume in.
func (s server) storageClasses(w http.ResponseWriter, _ *http.Request, _ api.UserInfo, _ string) error {
	classes := s.cfg.Tenant.StorageClasses
	if classes == nil {
		classes = []config.StorageClass{}
	}
	write(w, http.StatusOK, classes)
	return nil
}

func (s server) listVolumes(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	out, err := s.doListVolumes(r.Context(), u)
	return storageResult(w, http.StatusOK, out, err)
}

func (s server) doListVolumes(ctx context.Context, u api.UserInfo) ([]api.VolumeInfo, error) {
	volumes, err := s.jobs.Storage.ListVolumes(ctx, u.Namespace)
	return volumes, err
}

func (s server) createVolume(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	var req api.CreateVolumeRequest
	if err := readRequest(w, r, 64<<10, &req); err != nil {
		return err
	}
	out, err := s.doCreateVolume(r.Context(), u, req)
	return storageResult(w, http.StatusCreated, out, err)
}

func (s server) doCreateVolume(ctx context.Context, u api.UserInfo, req api.CreateVolumeRequest) (api.VolumeInfo, error) {
	volume, err := mutateTenantStorage(ctx, s, u.Namespace, func() (api.VolumeInfo, error) {
		return s.jobs.Storage.CreateVolume(ctx, u.Namespace, req)
	})
	return volume, err
}

func (s server) resizeVolume(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	var req api.ResizeVolumeRequest
	if err := readRequest(w, r, 64<<10, &req); err != nil {
		return err
	}
	name := r.PathValue("name")
	out, err := s.doResizeVolume(r.Context(), u, name, req)
	return storageResult(w, http.StatusOK, out, err)
}

func (s server) doResizeVolume(ctx context.Context, u api.UserInfo, name string, req api.ResizeVolumeRequest) (api.VolumeInfo, error) {
	volume, err := mutateTenantStorage(ctx, s, u.Namespace, func() (api.VolumeInfo, error) {
		return s.jobs.Storage.ResizeVolume(ctx, u.Namespace, name, req)
	})
	return volume, err
}

func (s server) deleteVolume(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	name := r.PathValue("name")
	err := s.doDeleteVolume(r.Context(), u, name)
	return storageResult(w, http.StatusNoContent, nil, err)
}

func (s server) doDeleteVolume(ctx context.Context, u api.UserInfo, name string) error {
	_, err := mutateTenantStorage(ctx, s, u.Namespace, func() (struct{}, error) {
		return struct{}{}, s.jobs.Storage.DeleteVolume(ctx, u.Namespace, name)
	})
	if err != nil {
		return err
	}
	return nil
}
