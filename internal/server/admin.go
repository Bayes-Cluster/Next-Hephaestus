package server

import (
	"database/sql"
	"errors"
	"net/http"
	"net/mail"
	"slices"
	"strconv"
	"strings"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/auth"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/directory"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
)

func (s server) registerPhase4(mux *routes) {
	wrap := func(next func(http.ResponseWriter, *http.Request) error) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if s.db == nil {
				respondError(w, r, denied("UNAVAILABLE", "persistent storage is unavailable"))
				return
			}
			if err := next(w, r); err != nil {
				respondError(w, r, err)
			}
		}
	}
	protect := func(next handler) http.HandlerFunc {
		return s.protected(func(w http.ResponseWriter, r *http.Request, u api.UserInfo, token string) error {
			if s.db == nil {
				return denied("UNAVAILABLE", "persistent storage is unavailable")
			}
			return next(w, r, u, token)
		})
	}
	mux.HandleFunc("GET /auth/login", wrap(s.login))
	mux.HandleFunc("GET /auth/callback", wrap(s.callback))
	mux.HandleFunc("POST /auth/logout", wrap(s.logout))
	mux.HandleFunc("GET /auth/app-redirect", wrap(s.appRedirect))
	mux.HandleFunc("GET /api/v1/admin/tenants", protect(s.adminTenants))
	mux.HandleFunc("POST /api/v1/me/avatar/init", protect(s.initMyAvatar))
	mux.HandleFunc("POST /api/v1/admin/tenants/{id}/avatar/init", protect(s.initTenantAvatar))
	mux.HandleFunc("GET /api/v1/tenants/{id}/avatar", protect(s.tenantAvatar))
	mux.HandleFunc("POST /api/v1/admin/users", protect(s.createUser))
	mux.HandleFunc("PATCH /api/v1/admin/tenants/{id}", protect(s.patchTenant))
	mux.HandleFunc("DELETE /api/v1/admin/users/{username}", protect(s.deleteUser))
	mux.HandleFunc("GET /api/v1/admin/cluster", protect(s.cluster))
	mux.HandleFunc("GET /api/v1/admin/audit", protect(s.auditPage))
	mux.HandleFunc("GET /api/v1/billing/summary", protect(s.billingSummary))
	mux.HandleFunc("GET /api/v1/billing/ledger", protect(s.ledger))
	mux.HandleFunc("GET /api/v1/billing/usage", protect(s.billingUsage))
	mux.HandleFunc("POST /api/v1/billing/webhooks/{provider}", wrap(s.webhook))
	mux.HandleFunc("GET /api/v1/admin/billing/summary", protect(s.adminBilling))
	mux.HandleFunc("POST /api/v1/admin/billing/credits", protect(s.credit))
}

func (s server) adminTenants(w http.ResponseWriter, r *http.Request, _ api.UserInfo, _ string) error {
	tenants, err := s.db.Tenants(r.Context())
	if err != nil {
		return err
	}
	if s.directory != nil {
		users, err := s.directory.List(r.Context())
		if err != nil {
			return err
		}
		for _, user := range users {
			name, err := auth.SanitizeUsername(user.Username)
			if err != nil {
				continue
			}
			source := "local"
			if user.SourceID != 0 {
				source = "external_sso"
			}
			matched := false
			for i := range tenants {
				if tenants[i].Issuer == s.cfg.Auth.IssuerURL && tenants[i].Username == name {
					tenants[i].GiteaSourceID, tenants[i].AuthSource = user.SourceID, source
					matched = true
				}
			}
			if !matched {
				tenants = append(tenants, api.AdminTenantInfo{Issuer: s.cfg.Auth.IssuerURL, Username: name, Email: user.Email, Namespace: "u-" + name,
					AuthSource: source, GiteaSourceID: user.SourceID, Status: "pending_approval", Role: "member", BillingState: "normal", AllowedDatasets: []string{}})
			}
		}
	}
	for i := range tenants {
		tenants[i].GravatarURL = gravatarURL(tenants[i].Email)
	}
	write(w, http.StatusOK, map[string]any{"tenants": tenants, "directory_enabled": s.directory != nil, "gitea_auth_sources_url": s.authSourcesURL()})
	return nil
}

func (s server) validateTenantPatch(p api.TenantPatch) error {
	if p.ResetAllowedDatasets && p.AllowedDatasets != nil {
		return invalid("allowed_datasets and reset_allowed_datasets cannot be combined")
	}
	if p.MaxStorage != nil && *p.MaxStorage != "" {
		if _, err := config.StorageQuantity(*p.MaxStorage); err != nil {
			return invalid("max_storage must be a positive storage quantity or an empty string to reset")
		}
	}
	if p.MaxVolumes != nil && (*p.MaxVolumes < 0 || *p.MaxVolumes > 2147483647 || p.ResetMaxVolumes) {
		return invalid("max_volumes must be between 0 and 2147483647 and cannot be set when reset_max_volumes is true")
	}
	if p.Status != nil && !slices.Contains([]string{"active", "pending_approval", "suspended"}, *p.Status) {
		return invalid("invalid tenant status")
	}
	if p.Role != nil && !slices.Contains([]string{"admin", "member"}, *p.Role) {
		return invalid("invalid tenant role")
	}
	for _, name := range []*string{p.ClusterQueue, p.Cohort} {
		if name != nil && *name != "" && !config.IsName(*name) {
			return invalid("invalid queue or cohort name")
		}
	}
	if p.IsolationProfile != nil && !slices.Contains([]string{"", "shared-vgpu", "exclusive-gpu", "mig"}, *p.IsolationProfile) {
		return invalid("invalid isolation profile")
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

func (s server) createUser(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	var in struct {
		directory.CreateUser
		Role            string    `json:"role"`
		ClusterQueue    string    `json:"cluster_queue"`
		Cohort          string    `json:"cohort"`
		AllowedDatasets *[]string `json:"allowed_datasets"`
		Credit          int64     `json:"initial_credit_micros"`
	}
	if err := readRequest(w, r, 64<<10, &in); err != nil {
		return err
	}
	name, err := auth.SanitizeUsername(in.Username)
	email, emailErr := mail.ParseAddress(in.Email)
	if err != nil || emailErr != nil || email.Address != in.Email || in.Credit < 0 || s.directory != nil && in.Password == "" {
		return invalid("invalid local user fields")
	}
	if in.Role == "" {
		in.Role = "member"
	}
	if err := s.validateTenantPatch(api.TenantPatch{Role: &in.Role, ClusterQueue: &in.ClusterQueue, Cohort: &in.Cohort, AllowedDatasets: in.AllowedDatasets}); err != nil {
		return err
	}
	current, err := s.db.Tenants(r.Context())
	if err != nil {
		return err
	}
	for _, t := range current {
		if t.Namespace == "u-"+name || t.Issuer == s.cfg.Auth.IssuerURL && t.Username == name {
			return denied("CONFLICT", "tenant already exists")
		}
	}
	in.Username = name
	t := api.AdminTenantInfo{Issuer: s.cfg.Auth.IssuerURL, Username: name, Email: in.Email, Namespace: "u-" + name, Role: in.Role,
		ClusterQueue: in.ClusterQueue, Cohort: in.Cohort}
	if in.AllowedDatasets != nil {
		t.AllowedDatasets = *in.AllowedDatasets
	}
	if s.directory != nil {
		if _, err = s.directory.Create(r.Context(), in.CreateUser); err != nil {
			if errors.Is(err, directory.ErrConflict) {
				return denied("CONFLICT", "directory user already exists")
			}
			return err
		}
	}
	t, err = s.db.Preprovision(r.Context(), t, in.Credit, u.Username)
	if err != nil {
		return err
	}
	t.GravatarURL = gravatarURL(t.Email)
	write(w, http.StatusCreated, t)
	return nil
}

func (s server) patchTenant(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	var patch api.TenantPatch
	if err := readRequest(w, r, 64<<10, &patch); err != nil {
		return err
	}
	if err := s.validateTenantPatch(patch); err != nil {
		return err
	}
	t, err := s.db.Patch(r.Context(), r.PathValue("id"), patch, u.Username)
	if errors.Is(err, sql.ErrNoRows) {
		return denied("NOT_FOUND", "tenant not found")
	}
	if err != nil {
		return err
	}
	write(w, http.StatusOK, t)
	return nil
}

func (s server) deleteUser(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	name, err := auth.SanitizeUsername(r.PathValue("username"))
	if err != nil {
		return invalid("invalid username")
	}
	rows, err := s.db.Tenants(r.Context())
	if err != nil {
		return err
	}
	var targets []string
	for _, t := range rows {
		if t.Username != name || t.Issuer != s.cfg.Auth.IssuerURL {
			continue
		}
		if t.AuthSource == "external_sso" || t.GiteaSourceID != 0 {
			return denied("CONFLICT", directory.ErrExternalUser.Error())
		}
		targets = append(targets, t.ID)
	}
	if s.directory != nil {
		err := s.directory.Delete(r.Context(), name)
		if errors.Is(err, directory.ErrExternalUser) {
			return denied("CONFLICT", err.Error())
		}
		if err != nil && !errors.Is(err, directory.ErrNotFound) {
			return err
		}
		if len(targets) == 0 && errors.Is(err, directory.ErrNotFound) {
			return denied("NOT_FOUND", "user not found")
		}
	} else if len(targets) == 0 {
		return denied("NOT_FOUND", "user not found")
	}
	if err := s.db.SuspendUsers(r.Context(), targets, u.Username, name); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (s server) cluster(w http.ResponseWriter, r *http.Request, _ api.UserInfo, _ string) error {
	out, err := s.jobs.Observer.Cluster(r.Context())
	if err == nil {
		write(w, http.StatusOK, out)
	}
	return err
}

func page(r *http.Request) (int, int, error) {
	limit, offset := 50, 0
	for _, p := range []struct {
		name  string
		value *int
	}{{"limit", &limit}, {"offset", &offset}} {
		if raw := r.URL.Query().Get(p.name); raw != "" {
			n, err := strconv.Atoi(raw)
			if err != nil || n < 0 || p.name == "limit" && (n < 1 || n > 500) {
				return 0, 0, invalid("invalid " + p.name)
			}
			*p.value = n
		}
	}
	return limit, offset, nil
}

func (s server) auditPage(w http.ResponseWriter, r *http.Request, _ api.UserInfo, _ string) error {
	limit, offset, err := page(r)
	if err != nil {
		return err
	}
	entries, total, err := s.db.AuditPage(r.Context(), limit, offset, r.URL.Query().Get("q"))
	if err == nil {
		write(w, http.StatusOK, map[string]any{"entries": entries, "total": total})
	}
	return err
}

func csvText(v string) string {
	if trimmed := strings.TrimSpace(v); trimmed != "" && strings.ContainsRune("=+-@", rune(trimmed[0])) {
		return "'" + v
	}
	return v
}
