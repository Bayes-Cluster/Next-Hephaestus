package server

import (
	"context"
	"database/sql"
	"errors"
	"net/http"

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
}

func (s server) listGroups(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	groups, err := s.db.GroupsForTenant(r.Context(), u.TenantID)
	return storageResult(w, http.StatusOK, groups, err)
}

func (s server) selectDefaultGroup(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	return storageResult(w, http.StatusNoContent, nil, s.db.SetDefaultGroup(r.Context(), u.TenantID, r.PathValue("id")))
}

// requireGroupAdmin admits platform admins and the administrators of one group. Callers
// outside the group look the same as a missing group.
func (s server) requireGroupAdmin(ctx context.Context, u api.UserInfo, id string) error {
	if u.Role == "admin" {
		return nil
	}
	if err := tenantActive(u.Status); err != nil {
		return err
	}
	membership, err := s.db.ResolveGroup(ctx, u.TenantID, id)
	if err != nil {
		return err
	}
	if membership.Role != "admin" {
		return denied("FORBIDDEN", "group administrator role required")
	}
	return nil
}

func (s server) getGroup(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	id := r.PathValue("id")
	if err := s.requireGroupAdmin(r.Context(), u, id); err != nil {
		return err
	}
	groups, err := s.db.Groups(r.Context(), id)
	if err != nil {
		return err
	}
	write(w, http.StatusOK, groups[0])
	return nil
}

func (s server) setGroupMember(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	id := r.PathValue("id")
	if err := s.requireGroupAdmin(r.Context(), u, id); err != nil {
		return err
	}
	var req api.SetGroupMemberRequest
	if err := readRequest(w, r, 64<<10, &req); err != nil {
		return err
	}
	if req.Role != "admin" && req.Role != "member" {
		return invalid("role must be admin or member")
	}
	return storageResult(w, http.StatusNoContent, nil, s.db.SetGroupMember(r.Context(), id, r.PathValue("tenant"), req.Role, u.Username))
}

func (s server) removeGroupMember(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	id := r.PathValue("id")
	if err := s.requireGroupAdmin(r.Context(), u, id); err != nil {
		return err
	}
	return storageResult(w, http.StatusNoContent, nil, s.db.RemoveGroupMember(r.Context(), id, r.PathValue("tenant"), u.Username))
}

func (s server) adminGroups(w http.ResponseWriter, r *http.Request, _ api.UserInfo, _ string) error {
	groups, err := s.db.Groups(r.Context(), "")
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
	write(w, http.StatusCreated, api.Group{ID: req.ID, Members: []api.GroupMember{}})
	return nil
}
