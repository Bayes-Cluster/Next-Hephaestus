package server

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/k8s"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/store"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
)

func (s server) registerArtifacts(mux *routes) {
	routes := map[string]handler{
		"GET /api/v1/artifacts":                             s.listArtifacts,
		"POST /api/v1/artifacts":                            s.createArtifact,
		"GET /api/v1/artifacts/{id}":                        s.getArtifact,
		"POST /api/v1/artifacts/{id}/versions":              s.createArtifactVersion,
		"POST /api/v1/artifacts/{id}/publish":               s.publishArtifact,
		"POST /api/v1/artifacts/{id}/import":                s.importArtifact,
		"POST /api/v1/job-history/{uid}/artifact":           s.saveJobArtifact,
		"DELETE /api/v1/artifacts/{id}":                     s.deleteArtifact,
		"GET /api/v1/admin/artifacts/pending":               s.pendingArtifacts,
		"POST /api/v1/admin/artifacts/{id}/approve":         s.decideArtifact(api.ApprovalDecision{Approve: true}),
		"POST /api/v1/admin/artifacts/{id}/reject":          s.decideArtifact(api.ApprovalDecision{}),
		"GET /api/v1/admin/storage/settings":                s.storageSettings,
		"PATCH /api/v1/admin/storage/settings":              s.updateStorageSettings,
		"PATCH /api/v1/admin/storage/settings/tenants/{id}": s.updateTenantStorageSettings,
	}
	for pattern, next := range routes {
		mux.HandleFunc(pattern, s.protected(func(w http.ResponseWriter, r *http.Request, u api.UserInfo, token string) error {
			if s.db == nil {
				return denied("UNAVAILABLE", "persistent storage is unavailable")
			}
			err := next(w, r, u, token)
			if errors.Is(err, sql.ErrNoRows) {
				return denied("NOT_FOUND", "artifact or version is unavailable")
			}
			return err
		}))
	}
}

func (s server) listArtifacts(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	kind := r.URL.Query().Get("type")
	ctx, err := s.groupRequest(r, u)
	if err != nil {
		return err
	}
	out, err := s.doListArtifacts(ctx, u, kind)
	return storageResult(w, http.StatusOK, out, err)
}

func (s server) doListArtifacts(ctx context.Context, u api.UserInfo, kind string) ([]api.Artifact, error) {
	if kind != "" && !k8s.ValidArtifactType(kind) {
		return *new([]api.Artifact), invalid("type must be dataset or model")
	}
	items, err := s.db.Artifacts(ctx, u.TenantID, kind)
	if err != nil {
		return *new([]api.Artifact), err
	}
	if kind != "model" {
		items = append(items, s.jobs.Transfers.StaticArtifacts(ctx)...)
	}
	return items, nil
}

func (s server) getArtifact(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	ctx, err := s.groupRequest(r, u)
	if err != nil {
		return err
	}
	list, err := s.db.Artifacts(ctx, u.TenantID, "")
	if err != nil {
		return err
	}
	list = append(list, s.jobs.Transfers.StaticArtifacts(ctx)...)
	i := slices.IndexFunc(list, func(a api.Artifact) bool { return a.ID == r.PathValue("id") })
	if i < 0 {
		return sql.ErrNoRows
	}
	write(w, http.StatusOK, list[i])
	return nil
}

func (s server) requireStoragePool() error {
	if s.cfg.StoragePool.SharedStorageClass == "" {
		return denied("UNAVAILABLE", "artifact storage requires storage_pool.shared_storage_class")
	}
	return nil
}

func (s server) createArtifact(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	var req api.CreateArtifactRequest
	if err := readRequest(w, r, 16<<10, &req); err != nil {
		return err
	}
	out, err := s.doCreateArtifact(r.Context(), u, req)
	return storageResult(w, http.StatusCreated, out, err)
}

func (s server) doCreateArtifact(ctx context.Context, u api.UserInfo, req api.CreateArtifactRequest) (api.Artifact, error) {
	if err := s.requireStoragePool(); err != nil {
		return *new(api.Artifact), err
	}
	if !k8s.ValidArtifactName(req.Name) || !k8s.ValidArtifactType(req.Type) {
		return *new(api.Artifact), invalid("artifact name must be an RFC 1123 label and type must be dataset or model")
	}
	owner := s.jobs.Transfers.ArtifactOwner(u.Namespace)
	if req.GroupID != "" {
		if _, err := s.withGroup(ctx, u, req.GroupID); err != nil {
			return api.Artifact{}, err
		}
		owner = "group/" + req.GroupID
	}
	a, _, err := s.db.CreateArtifact(ctx, u.TenantID, owner, req.Type, req.Name)
	return a, err
}

func (s server) createArtifactVersion(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	out, err := s.doNewArtifactVersion(r.Context(), u, r.PathValue("id"))
	return storageResult(w, http.StatusCreated, out, err)
}

func (s server) doNewArtifactVersion(ctx context.Context, u api.UserInfo, id string) (api.ArtifactVersion, error) {
	if err := s.requireStoragePool(); err != nil {
		return api.ArtifactVersion{}, err
	}
	return s.db.AddArtifactVersion(ctx, u.TenantID, id)
}

func (s server) publishArtifact(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	var req api.PublishArtifactRequest
	if err := readRequest(w, r, 16<<10, &req); err != nil {
		return err
	}
	id := r.PathValue("id")
	out, err := s.doPublishArtifact(r.Context(), u, id, req)
	return storageResult(w, http.StatusAccepted, out, err)
}

func (s server) doPublishArtifact(ctx context.Context, u api.UserInfo, id string, req api.PublishArtifactRequest) (api.ArtifactVersion, error) {
	if err := s.requireStoragePool(); err != nil {
		return *new(api.ArtifactVersion), err
	}
	if req.Version < 1 {
		return *new(api.ArtifactVersion), invalid("version must be positive")
	}
	v, err := s.db.RequestPublication(ctx, u.TenantID, id, req.Version, s.cfg.StoragePool.ApprovalRequired(), u.Role == "admin")
	return v, err
}

func (s server) importArtifact(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	if err := s.requireStoragePool(); err != nil {
		return err
	}
	var req api.ImportArtifactRequest
	if err := readRequest(w, r, 16<<10, &req); err != nil {
		return err
	}
	out, err := s.doImportArtifact(r.Context(), u, r.PathValue("id"), req)
	return storageResult(w, http.StatusAccepted, out, err)
}

// doImportArtifact queues the import Job under the selected billing group.
func (s server) doImportArtifact(ctx context.Context, u api.UserInfo, id string, req api.ImportArtifactRequest) (api.ArtifactImport, error) {
	if err := s.requireStoragePool(); err != nil {
		return api.ArtifactImport{}, err
	}
	ctx, err := s.submitGroup(ctx, u, req.Group)
	if err != nil {
		return api.ArtifactImport{}, err
	}
	v, err := s.db.PrivateArtifactVersion(ctx, u.TenantID, id, req.Version)
	if err != nil {
		return api.ArtifactImport{}, err
	}
	if group, ok := strings.CutPrefix(v.Owner, "group/"); ok && group != config.Group(ctx).ID {
		return api.ArtifactImport{}, denied("NOT_FOUND", "artifact is unavailable in the selected group")
	}
	// The transfer Job is named after the version. A version a saved job fills is completed by
	// its recorded import alone, so no other import may take that Job first.
	if v.Import != nil {
		return api.ArtifactImport{}, denied("CONFLICT", "this version is filled by the import of a saved job")
	}
	name, err := s.jobs.Transfers.ImportArtifact(ctx, u.TenantID, u.Namespace, req.Source, v)
	return api.ArtifactImport{Job: name, Version: v}, err
}

func (s server) saveJobArtifact(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	var req api.SaveJobArtifactRequest
	if err := readRequest(w, r, 16<<10, &req); err != nil {
		return err
	}
	out, err := s.doSaveJobArtifact(r.Context(), u, r.URL.Query().Get("group"), r.PathValue("uid"), req)
	return storageResult(w, http.StatusAccepted, out, err)
}

// doSaveJobArtifact stores the run directory that a finished job of the caller's tenant retained
// as the next version of the caller's artifact, creating the artifact when needed. The transfer
// reconciler queues the copy, so the version reports an import until its Job ends. A retry that
// presents the idempotency key of an earlier save gets the version that save stored.
func (s server) doSaveJobArtifact(ctx context.Context, u api.UserInfo, group, uid string, req api.SaveJobArtifactRequest) (api.ArtifactImport, error) {
	if err := s.requireStoragePool(); err != nil {
		return api.ArtifactImport{}, err
	}
	if !k8s.ValidArtifactName(req.Name) || !k8s.ValidArtifactType(req.Type) {
		return api.ArtifactImport{}, invalid("artifact name must be an RFC 1123 label and type must be dataset or model")
	}
	if !validIdempotencyKey(req.IdempotencyKey) {
		return api.ArtifactImport{}, invalid("idempotency_key must be 1 to 128 letters, digits or one of -_.:")
	}
	// The import is charged to the group the job ran under, which is also the only group that may own the artifact.
	ctx, err := s.submitGroup(ctx, u, group)
	if err != nil {
		return api.ArtifactImport{}, err
	}
	group = config.Group(ctx).ID
	if req.GroupID != "" && req.GroupID != group {
		return api.ArtifactImport{}, invalid("group_id must name the job's group")
	}
	owner := s.jobs.Transfers.ArtifactOwner(u.Namespace)
	if req.GroupID != "" {
		owner = "group/" + group
	}
	save := store.JobArtifactSave{TenantID: u.TenantID, Key: req.IdempotencyKey, JobUID: uid, Group: group, Owner: owner, Type: req.Type, Name: req.Name}
	if v, found, err := s.db.SavedJobArtifact(ctx, save); found || err != nil {
		return api.ArtifactImport{Job: k8s.ArtifactImportJob(v.ID), Version: v}, err
	}
	jobs, err := s.db.JobHistory(ctx, u.TenantID, group, uid)
	if err != nil {
		return api.ArtifactImport{}, err
	}
	// A job UID addresses one run of a name that later runs may reuse.
	if len(jobs) != 1 || jobs[0].Namespace != u.Namespace {
		return api.ArtifactImport{}, denied("NOT_FOUND", "job not found")
	}
	if !jobs[0].Terminal {
		return api.ArtifactImport{}, denied("CONFLICT", "job has not finished")
	}
	save.Source, err = s.jobs.Transfers.WorkspaceSource(ctx, u.Namespace, jobs[0].RunDirectory)
	if err != nil {
		return api.ArtifactImport{}, err
	}
	v, err := s.db.SaveJobArtifact(ctx, save)
	return api.ArtifactImport{Job: k8s.ArtifactImportJob(v.ID), Version: v}, err
}

// validIdempotencyKey admits the opaque tokens clients generate for a request, such as a UUID.
func validIdempotencyKey(key string) bool {
	return key != "" && len(key) <= 128 && strings.IndexFunc(key, func(r rune) bool {
		return !strings.ContainsRune("abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_.:", r)
	}) < 0
}

func (s server) deleteArtifact(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	id := r.PathValue("id")
	err := s.doDeleteArtifact(r.Context(), u, id)
	return storageResult(w, http.StatusNoContent, nil, err)
}

func (s server) doDeleteArtifact(ctx context.Context, u api.UserInfo, id string) error {
	err := s.db.DeleteArtifact(ctx, u.TenantID, id, u.Role == "admin")
	return err
}

func (s server) pendingArtifacts(w http.ResponseWriter, r *http.Request, _ api.UserInfo, _ string) error {
	pending, err := s.db.ArtifactCopies(r.Context(), "pending_approval")
	if err != nil {
		return err
	}
	versions := make([]api.ArtifactVersion, 0, len(pending))
	for _, request := range pending {
		versions = append(versions, request.ArtifactVersion)
	}
	write(w, http.StatusOK, versions)
	return nil
}

func (s server) decideArtifact(decision api.ApprovalDecision) handler {
	return func(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
		v, err := s.db.DecidePublication(r.Context(), r.PathValue("id"), u.Username, decision.Approve)
		if err == nil {
			write(w, http.StatusOK, v)
		}
		return err
	}
}

func (s server) storageSettings(w http.ResponseWriter, r *http.Request, _ api.UserInfo, _ string) error {
	required, err := s.db.PublicApproval(r.Context(), s.cfg.StoragePool.ApprovalRequired())
	if err == nil {
		write(w, http.StatusOK, api.StorageSettings{RequirePublicApproval: required})
	}
	return err
}

func (s server) updateTenantStorageSettings(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	var req struct {
		PublicApprovalExempt *bool `json:"public_approval_exempt"`
	}
	if err := readRequest(w, r, 16<<10, &req); err != nil {
		return err
	}
	if req.PublicApprovalExempt == nil {
		return invalid("public_approval_exempt is required")
	}
	if err := s.db.SetTenantApprovalExempt(r.Context(), r.PathValue("id"), *req.PublicApprovalExempt, u.Username); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (s server) updateStorageSettings(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	var req struct {
		RequirePublicApproval *bool `json:"require_public_approval"`
	}
	if err := readRequest(w, r, 16<<10, &req); err != nil {
		return err
	}
	if req.RequirePublicApproval == nil {
		return invalid("require_public_approval is required")
	}
	if err := s.db.SetPublicApproval(r.Context(), *req.RequirePublicApproval, u.Username); err != nil {
		return err
	}
	write(w, http.StatusOK, api.StorageSettings{RequirePublicApproval: *req.RequirePublicApproval})
	return nil
}
