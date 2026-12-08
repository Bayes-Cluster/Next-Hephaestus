package server

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strconv"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/storage"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
)

func (s server) registerData(mux *routes) {
	mux.HandleFunc("GET /api/v1/data", s.protect(accessActive, s.listData))
	mux.HandleFunc("POST /api/v1/data/presign-upload", s.protect(accessActive, s.presignData(http.MethodPut)))
	mux.HandleFunc("POST /api/v1/data/presign-download", s.protect(accessActive, s.presignData(http.MethodGet)))
	mux.HandleFunc("DELETE /api/v1/data", s.protect(accessActive, s.deleteData))
	mux.HandleFunc("GET /api/v1/secrets", s.protect(accessActive, s.listSecrets))
	mux.HandleFunc("PUT /api/v1/secrets/{name}", s.protect(accessActive, s.setSecret))
	mux.HandleFunc("PATCH /api/v1/secrets/{name}", s.protect(accessActive, s.patchSecret))
	mux.HandleFunc("DELETE /api/v1/secrets/{name}", s.protect(accessActive, s.deleteSecret))
	mux.HandleFunc("GET /api/v1/storage-sources", s.protect(accessActive, s.listSources))
	mux.HandleFunc("POST /api/v1/storage-sources", s.protect(accessActive, s.addSource))
	mux.HandleFunc("DELETE /api/v1/storage-sources/{name}", s.protect(accessActive, s.deleteSource))
	mux.HandleFunc("POST /api/v1/exports", s.protect(accessActive, s.addExport))
	mux.HandleFunc("GET /api/v1/exports", s.protect(accessActive, s.listExports))
	mux.HandleFunc("GET /api/v1/exports/{id}", s.protect(accessActive, s.getExport))
	mux.HandleFunc("POST /api/v1/exports/{id}/retry", s.protect(accessActive, s.retryExport))
	mux.HandleFunc("POST /api/v1/exports/{id}/cancel", s.protect(accessActive, s.cancelExport))
}

func dataTenant(u api.UserInfo) error {
	if u.TenantID == "" {
		return denied("UNAVAILABLE", "persistent tenant identity is required")
	}
	return nil
}

func storageResult(w http.ResponseWriter, status int, out any, err error) error {
	if err == nil {
		if status == http.StatusNoContent {
			w.WriteHeader(status)
		} else {
			write(w, status, out)
		}
	}
	return err
}

func (s server) platform(u api.UserInfo) (*storage.S3, error) {
	if err := dataTenant(u); err != nil {
		return nil, err
	}
	if s.jobs.Transfers.ObjectStorage() == nil {
		return nil, denied("UNAVAILABLE", "platform object storage is disabled")
	}
	return s.jobs.Transfers.ObjectStorage(), nil
}

func (s server) listData(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	recursive, err := recursiveQuery(r)
	if err != nil {
		return err
	}
	prefix := r.URL.Query().Get("prefix")
	if r.URL.Query().Get("shallow") == "true" {
		if recursive {
			return invalid("shallow and recursive cannot both be true")
		}
		client, err := s.platform(u)
		if err != nil {
			return err
		}
		out, err := client.ListShallow(r.Context(), u.TenantID, prefix)
		return storageResult(w, http.StatusOK, out, err)
	}
	out, err := s.doListData(r.Context(), u, prefix, recursive)
	return storageResult(w, http.StatusOK, out, err)
}

func (s server) doListData(ctx context.Context, u api.UserInfo, prefix string, recursive bool) (api.DataListing, error) {
	client, err := s.platform(u)
	if err != nil {
		return *new(api.DataListing), err
	}
	out, err := client.List(ctx, u.TenantID, prefix, recursive)
	return out, err
}

func recursiveQuery(r *http.Request) (bool, error) {
	switch r.URL.Query().Get("recursive") {
	case "", "false":
		return false, nil
	case "true":
		return true, nil
	default:
		return false, invalid("recursive must be true or false")
	}
}

func (s server) presignData(method string) handler {
	return func(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
		client, err := s.platform(u)
		if err != nil {
			return err
		}
		var req api.DataPath
		if err := readRequest(w, r, 16<<10, &req); err != nil {
			return err
		}
		out, err := client.Presign(r.Context(), u.TenantID, req.Path, method, false)
		w.Header().Set("Cache-Control", "no-store")
		return storageResult(w, http.StatusOK, out, err)
	}
}

func (s server) deleteData(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	recursive, err := recursiveQuery(r)
	if err != nil {
		return err
	}
	path := r.URL.Query().Get("path")
	err = s.doDeleteData(r.Context(), u, path, recursive)
	return storageResult(w, http.StatusNoContent, nil, err)
}

func (s server) doDeleteData(ctx context.Context, u api.UserInfo, path string, recursive bool) error {
	client, err := s.platform(u)
	if err != nil {
		return err
	}
	return client.Delete(ctx, u.TenantID, path, recursive)
}

func (s server) listSecrets(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	out, err := s.doListSecrets(r.Context(), u)
	return storageResult(w, http.StatusOK, out, err)
}

func (s server) doListSecrets(ctx context.Context, u api.UserInfo) ([]api.SecretInfo, error) {
	out, err := s.jobs.Storage.ListSecrets(ctx, u.Namespace)
	return out, err
}

func (s server) setSecret(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	var values map[string]string
	if err := readRequest(w, r, 512<<10, &values); err != nil {
		return invalid("expected a JSON object mapping secret keys to strings")
	}
	host, err := s.gitBindingHost(r.Context(), u, r.PathValue("name"))
	if err != nil {
		return err
	}
	if host != "" && (values["username"] == "" || values["token"] == "") {
		return denied("CONFLICT", fmt.Sprintf("secret is bound to Git host %q; a rotation must keep nonempty username and token keys", host))
	}
	out, err := s.jobs.Storage.SetSecret(r.Context(), u.Namespace, r.PathValue("name"), values)
	return storageResult(w, http.StatusOK, out, err)
}

// gitBindingHost names the Git host a vault secret is bound to, if any. Without a store no
// bindings exist and nothing is protected; a store error fails closed, so a database blip
// refuses the write instead of silently dropping the reference guard.
func (s server) gitBindingHost(ctx context.Context, u api.UserInfo, name string) (string, error) {
	if s.db == nil || u.TenantID == "" {
		return "", nil
	}
	return s.db.GitCredentialForSecret(ctx, u.TenantID, name)
}

// deleteSecret refuses a secret a storage source or a Git credential binding references; a
// source whose secret disappears could no longer authenticate its exports, and a bound host
// would lose its clone credential.
func (s server) deleteSecret(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	if err := s.requireDataStore(u); err != nil {
		return err
	}
	name := r.PathValue("name")
	sources, err := s.db.StorageSources(r.Context(), u.TenantID)
	if err != nil {
		return err
	}
	for _, source := range sources {
		if source.SecretName == name {
			return denied("CONFLICT", fmt.Sprintf("storage source %q references this secret", source.Name))
		}
	}
	if host, err := s.gitBindingHost(r.Context(), u, name); err != nil {
		return err
	} else if host != "" {
		return denied("CONFLICT", fmt.Sprintf("secret is bound to Git host %q; unbind the host first", host))
	}
	return storageResult(w, http.StatusNoContent, nil, s.jobs.Storage.DeleteSecret(r.Context(), u.Namespace, name))
}

// patchSecret merges single keys into a user secret and removes others, without replacing the
// keys the request leaves out.
func (s server) patchSecret(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	var in struct {
		Set    map[string]string `json:"set"`
		Remove []string          `json:"remove"`
	}
	if err := readRequest(w, r, 512<<10, &in); err != nil {
		return err
	}
	if len(in.Set) == 0 && len(in.Remove) == 0 {
		return invalid("set at least one key or remove one")
	}
	host, err := s.gitBindingHost(r.Context(), u, r.PathValue("name"))
	if err != nil {
		return err
	}
	if host != "" {
		keys, err := s.jobs.Storage.SecretKeys(r.Context(), u.Namespace, r.PathValue("name"))
		if err != nil {
			return err
		}
		kept := map[string]bool{}
		for _, key := range keys {
			kept[key] = true
		}
		for key, value := range in.Set {
			kept[key] = true
			if value == "" && (key == "username" || key == "token") {
				return denied("CONFLICT", fmt.Sprintf("secret is bound to Git host %q; a rotation must keep nonempty username and token keys", host))
			}
		}
		for _, key := range in.Remove {
			delete(kept, key)
		}
		if !kept["username"] || !kept["token"] {
			return denied("CONFLICT", fmt.Sprintf("secret is bound to Git host %q; a rotation must keep nonempty username and token keys", host))
		}
	}
	out, err := s.jobs.Storage.PatchSecret(r.Context(), u.Namespace, r.PathValue("name"), in.Set, in.Remove)
	return storageResult(w, http.StatusOK, out, err)
}

func (s server) requireDataStore(u api.UserInfo) error {
	if s.db == nil {
		return denied("UNAVAILABLE", "persistent storage is unavailable")
	}
	return dataTenant(u)
}

func (s server) listSources(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	out, err := s.doListStorageSources(r.Context(), u)
	return storageResult(w, http.StatusOK, out, err)
}

func (s server) doListStorageSources(ctx context.Context, u api.UserInfo) ([]api.StorageSource, error) {
	if err := s.requireDataStore(u); err != nil {
		return nil, err
	}
	return s.db.StorageSources(ctx, u.TenantID)
}

func (s server) addSource(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	if err := s.requireDataStore(u); err != nil {
		return err
	}
	var req api.StorageSource
	if err := readRequest(w, r, 16<<10, &req); err != nil {
		return err
	}
	if !config.IsLabel(req.Name) || len(req.Bucket) < 3 || len(req.Bucket) > 63 || !config.IsName(req.Bucket) {
		return invalid("invalid source name or bucket")
	}
	if _, err := config.S3Endpoint(req.Endpoint); err != nil {
		return invalid(err.Error())
	}
	var err error
	req.Prefix, err = storage.Relative(req.Prefix)
	if err != nil {
		return err
	}
	if req.Region == "" {
		req.Region = "us-east-1"
	}
	if !config.IsLabel(req.Region) {
		return invalid("invalid source region")
	}
	if err := s.jobs.Storage.ValidateSourceSecret(r.Context(), u.Namespace, req.SecretName); err != nil {
		return err
	}
	created, err := s.db.AddStorageSource(r.Context(), u.TenantID, req)
	if err != nil {
		return err
	}
	if !created {
		return denied("ALREADY_EXISTS", "storage source already exists")
	}
	out, err := s.db.StorageSource(r.Context(), u.TenantID, req.Name)
	return storageResult(w, http.StatusCreated, out, err)
}

func (s server) deleteSource(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	if err := s.requireDataStore(u); err != nil {
		return err
	}
	deleted, err := s.db.DeleteStorageSource(r.Context(), u.TenantID, r.PathValue("name"))
	if err == nil && !deleted {
		err = denied("NOT_FOUND", "storage source unavailable")
	}
	return storageResult(w, http.StatusNoContent, nil, err)
}

func (s server) addExport(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	var req api.ExportRequest
	if err := readRequest(w, r, 16<<10, &req); err != nil {
		return err
	}
	out, err := s.doExportData(r.Context(), u, req)
	return storageResult(w, http.StatusAccepted, out, err)
}

func (s server) doExportData(ctx context.Context, u api.UserInfo, req api.ExportRequest) (api.DataExport, error) {
	if err := s.requireDataStore(u); err != nil {
		return *new(api.DataExport), err
	}
	out, err := mutateTenantStorage(ctx, s, u.Namespace, func() (api.DataExport, error) {
		return s.jobs.Transfers.AddExport(ctx, u, req)
	})
	return out, err
}

func (s server) listExports(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	out, err := s.doListExports(r.Context(), u)
	return storageResult(w, http.StatusOK, out, err)
}

func (s server) doListExports(ctx context.Context, u api.UserInfo) ([]api.DataExport, error) {
	if err := s.requireDataStore(u); err != nil {
		return *new([]api.DataExport), err
	}
	out, err := s.db.Exports(ctx, u.TenantID)
	return out, err
}

func (s server) findExport(ctx context.Context, u api.UserInfo, id string) (api.DataExport, error) {
	out, err := s.db.Export(ctx, u.TenantID, id)
	if errors.Is(err, sql.ErrNoRows) {
		err = denied("NOT_FOUND", "export unavailable")
	}
	return out, err
}

func (s server) getExport(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	if err := s.requireDataStore(u); err != nil {
		return err
	}
	out, err := s.findExport(r.Context(), u, r.PathValue("id"))
	return storageResult(w, http.StatusOK, out, err)
}

func (s server) retryExport(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	out, err := s.doRetryExport(r.Context(), u, r.PathValue("id"))
	return storageResult(w, http.StatusAccepted, out, err)
}

// doCancelExport cancels a queued or running export. The caller supplies the export it read.
// A finished export answers 409, only an id with no export at all answers 404, and an export
// that finished between the caller's read and this update matches nothing and answers 409 too.
func (s server) doCancelExport(ctx context.Context, u api.UserInfo, export api.DataExport) error {
	if export.Status != "pending" && export.Status != "running" {
		return denied("CONFLICT", "export already finished with status "+export.Status)
	}
	changed, err := s.db.CancelExport(ctx, u.TenantID, export.ID)
	if err != nil {
		return err
	}
	if !changed {
		return denied("CONFLICT", "export already finished")
	}
	return nil
}

// cancelExport cancels a queued or running export. A running attempt stops within one lease
// renewal, because the renewal refuses to overwrite a canceled row.
func (s server) cancelExport(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	if err := s.requireDataStore(u); err != nil {
		return err
	}
	export, err := s.findExport(r.Context(), u, r.PathValue("id"))
	if err != nil {
		return err
	}
	if err := s.doCancelExport(r.Context(), u, export); err != nil {
		return err
	}
	return storageResult(w, http.StatusNoContent, nil, nil)
}

func (s server) doRetryExport(ctx context.Context, u api.UserInfo, id string) (api.DataExport, error) {
	if err := s.requireDataStore(u); err != nil {
		return api.DataExport{}, err
	}
	out, err := s.findExport(ctx, u, id)
	if err != nil {
		return api.DataExport{}, err
	}
	changed, err := s.db.RetryExport(ctx, u.TenantID, id)
	if err != nil {
		return api.DataExport{}, err
	}
	if !changed {
		return api.DataExport{}, denied("ALREADY_EXISTS", "only failed exports can be retried (attempt "+strconv.Itoa(out.Attempts)+")")
	}
	return s.findExport(ctx, u, id)
}
