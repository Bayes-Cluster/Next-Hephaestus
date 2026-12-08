package server

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
)

func (s server) registerGroups(mux *routes) {
	protect := func(level access, next handler) http.HandlerFunc {
		return s.protect(level, func(w http.ResponseWriter, r *http.Request, u api.UserInfo, token string) error {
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
	mux.HandleFunc("GET /api/v1/groups", protect(accessPending, s.listGroups))
	mux.HandleFunc("PUT /api/v1/groups/{id}/default", protect(accessPending, s.selectDefaultGroup))
	mux.HandleFunc("GET /api/v1/groups/{id}", protect(accessPending, s.getGroup))
	mux.HandleFunc("GET /api/v1/groups/{id}/member-lookup", protect(accessPending, s.memberLookup))
	mux.HandleFunc("PUT /api/v1/groups/{id}/members/{tenant}", protect(accessPending, s.setGroupMember))
	mux.HandleFunc("DELETE /api/v1/groups/{id}/members/{tenant}", protect(accessPending, s.removeGroupMember))
	mux.HandleFunc("GET /api/v1/admin/groups", protect(accessAdmin, s.adminGroups))
	mux.HandleFunc("GET /api/v1/admin/options", protect(accessAdmin, s.adminOptions))
	mux.HandleFunc("POST /api/v1/admin/groups", protect(accessAdmin, s.createGroup))
	mux.HandleFunc("PATCH /api/v1/admin/groups/{id}", protect(accessAdmin, s.updateGroup))
	mux.HandleFunc("DELETE /api/v1/admin/groups/{id}", protect(accessAdmin, s.deleteGroup))
	mux.HandleFunc("GET /api/v1/admin/datasets", protect(accessAdmin, s.adminDatasets))
}

func (s server) deleteGroup(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	ctx, id := r.Context(), r.PathValue("id")
	err := s.db.DeleteGroup(ctx, id, u.Username, func() error {
		for _, dataset := range s.cfg.Datasets {
			if slices.Contains(dataset.AllowedGroups, id) {
				return denied("CONFLICT", fmt.Sprintf("group is referenced by dataset %q", dataset.Name))
			}
		}
		if s.jobs == nil || s.jobs.Observer == nil {
			return denied("UNAVAILABLE", "group workloads cannot be checked")
		}
		return s.jobs.Observer.CheckGroupReferences(ctx, id)
	})
	return storageResult(w, http.StatusNoContent, nil, err)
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

// memberLookup finds active tenants by username for a group administrator about to add a
// member, so they never need the platform tenant list. It returns IDs and usernames only.
func (s server) memberLookup(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	if err := requireGroupAdmin(u); err != nil {
		return err
	}
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if q == "" {
		return invalid("q is required")
	}
	candidates, err := s.db.MemberLookup(r.Context(), u, r.PathValue("id"), q, 10)
	return storageResult(w, http.StatusOK, candidates, err)
}

func (s server) adminGroups(w http.ResponseWriter, r *http.Request, _ api.UserInfo, _ string) error {
	groups, err := s.db.Groups(r.Context())
	return storageResult(w, http.StatusOK, groups, err)
}

// createGroup adds a group under a display name and returns it with the ID the store derived.
func (s server) createGroup(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	var req api.CreateGroupRequest
	if err := readRequest(w, r, 64<<10, &req); err != nil {
		return err
	}
	group, err := s.db.CreateGroup(r.Context(), req, u.Username)
	return storageResult(w, http.StatusCreated, group, err)
}

func (s server) validateGroupPatch(p api.GroupPatch) error {
	if p.ResetAllowedDatasets && p.AllowedDatasets != nil {
		return invalid("allowed_datasets and reset_allowed_datasets cannot be combined")
	}
	if p.Status != nil && *p.Status != "active" && *p.Status != "archived" {
		return invalid("status must be active or archived")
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

// updateGroup renames a group or binds it to another ClusterQueue, cohort or dataset
// allowlist. Members pick the change up the next time their namespace is reconciled.
func (s server) updateGroup(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	var patch api.GroupPatch
	if err := readRequest(w, r, 64<<10, &patch); err != nil {
		return err
	}
	if err := s.validateGroupPatch(patch); err != nil {
		return err
	}
	if err := s.validateGroupBinding(r.Context(), r.PathValue("id"), patch); err != nil {
		return err
	}
	return storageResult(w, http.StatusNoContent, nil, s.db.UpdateGroup(r.Context(), r.PathValue("id"), patch, u.Username))
}

// adminOptions lists what an administrator picks from when binding a group to a queue or
// restricting an isolation profile.
func (s server) adminOptions(w http.ResponseWriter, r *http.Request, _ api.UserInfo, _ string) error {
	queues, err := s.clusterQueues(r.Context())
	if err != nil {
		return err
	}
	write(w, http.StatusOK, api.AdminOptions{ClusterQueues: queues, DefaultClusterQueue: s.cfg.Tenant.DefaultClusterQueue,
		IsolationProfiles: api.IsolationProfiles})
	return nil
}

// clusterQueues lists the ClusterQueues of the cluster. Kueue being unreachable is reported as
// such, not as an empty list that would make every queue look unknown.
func (s server) clusterQueues(ctx context.Context) ([]api.ClusterQueueOption, error) {
	queues, err := s.jobs.Observer.ClusterQueues(ctx)
	if err != nil {
		return nil, api.Error{Code: "UNAVAILABLE", Message: "ClusterQueues are unavailable: " + err.Error()}
	}
	return queues, nil
}

// validateGroupBinding checks the queue and cohort a patch leaves a group bound to against the
// cluster, so that a binding is refused when it is saved instead of by every workload the
// group submits later. The reconciler makes the same check each time it uses a binding, which
// covers a queue that moves to another cohort afterwards. A patch that touches neither the
// queue nor the cohort needs no cluster access.
func (s server) validateGroupBinding(ctx context.Context, id string, p api.GroupPatch) error {
	if p.ClusterQueue == nil && p.Cohort == nil {
		return nil
	}
	group, err := s.db.GroupByID(ctx, id)
	if err != nil {
		return err
	}
	queue, cohort := group.ClusterQueue, group.Cohort
	if p.ClusterQueue != nil {
		queue = *p.ClusterQueue
	}
	if p.Cohort != nil {
		cohort = *p.Cohort
	}
	queues, err := s.clusterQueues(ctx)
	if err != nil {
		return err
	}
	// An unbound group follows the configured default queue, which may not exist yet.
	name := s.cfg.Tenant.ClusterQueue(queue)
	var bound *api.ClusterQueueOption
	for i := range queues {
		if queues[i].Name == name {
			bound = &queues[i]
		}
	}
	if queue != "" && bound == nil {
		return invalid(fmt.Sprintf("ClusterQueue %q is not in the cluster", queue))
	}
	if cohort != "" && (bound == nil || bound.Cohort != cohort) {
		return invalid(fmt.Sprintf("ClusterQueue %q is not in cohort %q", name, cohort))
	}
	return nil
}
