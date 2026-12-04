package server

import (
	"database/sql"
	"errors"
	"net/http"
	"slices"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
)

func (s server) registerGroups(mux *routes) {
	protect := func(next handler) http.HandlerFunc {
		return s.protected(func(w http.ResponseWriter, r *http.Request, u api.UserInfo, token string) error {
			if s.db == nil {
				return denied("UNAVAILABLE", "persistent storage is unavailable")
			}
			err := next(w, r, u, token)
			if errors.Is(err, sql.ErrNoRows) {
				return denied("NOT_FOUND", "group or member not found")
			}
			return err
		})
	}
	mux.HandleFunc("GET /api/v1/groups", protect(s.listGroups))
	mux.HandleFunc("PUT /api/v1/groups/{id}/default", protect(s.selectDefaultGroup))
	mux.HandleFunc("GET /api/v1/groups/{id}", protect(s.getGroup))
	mux.HandleFunc("PUT /api/v1/groups/{id}/members/{tenant}", protect(s.setGroupMember))
	mux.HandleFunc("DELETE /api/v1/groups/{id}/members/{tenant}", protect(s.removeGroupMember))
	mux.HandleFunc("GET /api/v1/admin/groups", protect(s.adminGroups))
	mux.HandleFunc("POST /api/v1/admin/groups", protect(s.createGroup))
	mux.HandleFunc("PATCH /api/v1/admin/groups/{id}", protect(s.updateGroup))
	mux.HandleFunc("GET /api/v1/admin/datasets", protect(s.adminDatasets))
}

// adminDatasets lists every configured dataset. A group allowlist can only name these.
func (s server) adminDatasets(w http.ResponseWriter, _ *http.Request, _ api.UserInfo, _ string) error {
	datasets := []api.DatasetInfo{}
	for _, d := range s.cfg.Datasets {
		datasets = append(datasets, d.DatasetInfo)
	}
	write(w, http.StatusOK, datasets)
	return nil
}

func (s server) listGroups(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	groups, err := s.db.GroupsForTenant(r.Context(), u.TenantID)
	return storageResult(w, http.StatusOK, groups, err)
}

func (s server) selectDefaultGroup(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	return storageResult(w, http.StatusNoContent, nil, s.db.SetDefaultGroup(r.Context(), u.TenantID, r.PathValue("id")))
}

// requireGroupAdmin admits platform admins and active tenants. The store revalidates the
// caller's group administrator role under the lock of each operation, so a role revoked
// while a request is in flight never authorizes it. Callers outside the group look the same
// as a missing group.
func requireGroupAdmin(u api.UserInfo) error {
	if u.Role == "admin" {
		return nil
	}
	return tenantActive(u.Status)
}

func (s server) getGroup(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	if err := requireGroupAdmin(u); err != nil {
		return err
	}
	group, err := s.db.Group(r.Context(), u, r.PathValue("id"))
	if err != nil {
		return err
	}
	write(w, http.StatusOK, group)
	return nil
}

func (s server) setGroupMember(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	if err := requireGroupAdmin(u); err != nil {
		return err
	}
	var req api.SetGroupMemberRequest
	if err := readRequest(w, r, 64<<10, &req); err != nil {
		return err
	}
	if req.Role != "admin" && req.Role != "member" {
		return invalid("role must be admin or member")
	}
	return storageResult(w, http.StatusNoContent, nil, s.db.SetGroupMember(r.Context(), u, r.PathValue("id"), r.PathValue("tenant"), req.Role))
}

func (s server) removeGroupMember(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	if err := requireGroupAdmin(u); err != nil {
		return err
	}
	return storageResult(w, http.StatusNoContent, nil, s.db.RemoveGroupMember(r.Context(), u, r.PathValue("id"), r.PathValue("tenant")))
}

func (s server) adminGroups(w http.ResponseWriter, r *http.Request, _ api.UserInfo, _ string) error {
	groups, err := s.db.Groups(r.Context())
	return storageResult(w, http.StatusOK, groups, err)
}

func (s server) createGroup(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	var req api.CreateGroupRequest
	if err := readRequest(w, r, 64<<10, &req); err != nil {
		return err
	}
	if err := s.db.CreateGroup(r.Context(), req.ID, u.Username); err != nil {
		return err
	}
	write(w, http.StatusCreated, api.Group{ID: req.ID, AllowedDatasets: []string{}, BillingState: "normal", Members: []api.GroupMember{}})
	return nil
}

func (s server) validateGroupPatch(p api.GroupPatch) error {
	if p.ResetAllowedDatasets && p.AllowedDatasets != nil {
		return invalid("allowed_datasets and reset_allowed_datasets cannot be combined")
	}
	for _, name := range []*string{p.ClusterQueue, p.Cohort} {
		if name != nil && *name != "" && !config.IsName(*name) {
			return invalid("invalid queue or cohort name")
		}
	}
	if p.AllowedDatasets != nil {
		for _, name := range *p.AllowedDatasets {
			if !slices.ContainsFunc(s.cfg.Datasets, func(d config.Dataset) bool { return d.Name == name }) {
				return invalid("unknown dataset")
			}
		}
	}
	return nil
}

// updateGroup binds a group to another ClusterQueue, cohort or dataset allowlist. Members
// pick the change up the next time their namespace is reconciled.
func (s server) updateGroup(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	var patch api.GroupPatch
	if err := readRequest(w, r, 64<<10, &patch); err != nil {
		return err
	}
	if err := s.validateGroupPatch(patch); err != nil {
		return err
	}
	return storageResult(w, http.StatusNoContent, nil, s.db.UpdateGroup(r.Context(), r.PathValue("id"), patch, u.Username))
}
