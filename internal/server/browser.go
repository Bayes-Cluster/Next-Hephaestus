package server

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/auth"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/directory"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/store"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
)

func (s server) identify(ctx context.Context, u api.UserInfo) (api.AdminTenantInfo, error) {
	var source *int64
	if u.Issuer == "heph:dev-static" {
		source = new(int64)
	} else if s.directory != nil {
		account, err := s.directory.Find(ctx, u.Username)
		if err != nil && !errors.Is(err, directory.ErrNotFound) {
			return api.AdminTenantInfo{}, err
		}
		if err == nil && (account.ID == 0 || strconv.FormatInt(account.ID, 10) == u.Subject) {
			source = &account.SourceID
		}
	}
	admin := slices.Contains(s.cfg.Auth.AdminUsernames, u.Username)
	for _, group := range u.Groups {
		admin = admin || slices.Contains(s.cfg.Auth.AdminGroups, group)
	}
	return s.db.UpsertIdentity(ctx, u, s.cfg.Tenant.AutoApprove, admin, source)
}

func denied(code, message string) error { return api.Error{Code: code, Message: message} }

func (s server) billingMode() string {
	if s.cfg.Billing.Mode == "" {
		return "showback"
	}
	return s.cfg.Billing.Mode
}

func (s server) authSourcesURL() string {
	if s.directory == nil {
		return ""
	}
	return s.directory.AuthSourcesURL()
}

func (s server) user(t api.AdminTenantInfo, groups []string) api.UserInfo {
	if groups == nil {
		groups = []string{}
	}
	return api.UserInfo{ID: t.ID, AvatarState: t.AvatarState, Username: t.Username, Namespace: t.Namespace, Groups: groups, Email: t.Email,
		Role: t.Role, Status: t.Status, AuthSource: t.AuthSource, BillingMode: s.billingMode(), GiteaAuthSourcesURL: s.authSourcesURL(), TenantID: t.ID, Issuer: t.Issuer, Subject: t.Subject}
}

// access states how far a request may go before the tenant status gates it. Every protected
// route declares its level at registration, so the suspended-tenant cut-off is a property of
// the route table instead of a path-string scan in the middleware.
type access int

const (
	// accessOpen answers every tenant status: a suspended tenant may still learn who it is.
	accessOpen access = iota
	// accessPending keeps pending tenants reading their groups, billing and events; only
	// suspension cuts them off.
	accessPending
	// accessAdmin checks the administrator role and refuses a suspended tenant, while a
	// pending administrator keeps today's reach over the admin API.
	accessAdmin
	// accessActiveNoEnsure demands an active tenant but never reconciles or caches the
	// namespace: catalog reads ran without the ensure before, and token management and
	// group mutations never touch the tenant namespace.
	accessActiveNoEnsure
	// accessActive is everything else: the tenant must be active and the namespace is
	// ensured.
	accessActive
)

func (s server) authorize(w http.ResponseWriter, r *http.Request, level access, next handler) error {
	var u api.UserInfo
	var t api.AdminTenantInfo
	var token string
	var err error
	if c, cookieErr := r.Cookie(auth.SessionCookie); s.db != nil && r.Header.Get("Authorization") == "" && cookieErr == nil {
		if s.appDomain() != "" && r.PathValue("port") != "" {
			return denied("FORBIDDEN", "open browser apps through /auth/app-redirect")
		}
		if mutation(r.Method) && !auth.SameOrigin(r, auth.Origin(r, s.cfg.Web.PublicURL)) {
			return denied("FORBIDDEN", "cross-origin session request denied")
		}
		var groups []string
		t, groups, err = s.db.Session(r.Context(), c.Value)
		u = s.user(t, groups)
	} else {
		pat, tenant, isPAT, patErr := s.authenticateAPIToken(r)
		if isPAT {
			err = patErr
			if err == nil {
				if !permitsTokenREST(pat.Scope, r.Pattern) {
					return denied("FORBIDDEN", "API token scope does not permit this endpoint")
				}
				if err := tenantActive(tenant.Status); err != nil {
					return err
				}
				t, u = tenant, s.user(tenant, nil)
			}
		} else {
			u, token, err = s.auth.Authenticate(r)
		}
		if !isPAT && err == nil && s.db != nil {
			t, err = s.identifyBearer(r.Context(), u)
			if err != nil {
				return denied("UNAVAILABLE", "tenant is unavailable")
			}
			u = s.user(t, u.Groups)
		}
	}
	if err != nil {
		w.Header().Set("WWW-Authenticate", `Bearer realm="next-hephaestus"`)
		return denied("UNAUTHENTICATED", "valid session or bearer token required")
	}
	ctx, u, err := s.prepareOperation(r.Context(), u, t, level, mutation(r.Method))
	if err != nil {
		return err
	}
	r = r.WithContext(ctx)
	if err := next(w, r, u, token); err != nil {
		return err
	}
	if s.db != nil && level == accessActive && r.PathValue("port") == "" {
		s.auditWorkload(r.Context(), u, r.Method, strings.TrimPrefix(r.URL.Path, "/api/v1/"))
	}
	return nil
}

// prepareOperation authorizes the caller by the route's access level and, for active-only
// routes, resolves the tenant namespace: a read goes through the ensure cache, a mutation
// reconciles synchronously.
func (s server) prepareOperation(ctx context.Context, u api.UserInfo, t api.AdminTenantInfo, level access, mutation bool) (context.Context, api.UserInfo, error) {
	if s.db == nil {
		u.Role, u.Status, u.BillingMode, u.AuthSource = "member", "active", s.billingMode(), "local"
	}
	if level == accessAdmin && u.Role != "admin" {
		return ctx, u, denied("FORBIDDEN", "administrator role required")
	}
	switch level {
	case accessPending, accessAdmin:
		// Pending tenants keep reading what these routes share; only suspension cuts
		// them off.
		if u.Status != "active" && u.Status != "pending_approval" {
			return ctx, u, denied("TENANT_SUSPENDED", "tenant is suspended")
		}
	case accessActive, accessActiveNoEnsure:
		if err := tenantActive(u.Status); err != nil {
			return ctx, u, err
		}
	}
	ctx = config.WithGovernance(ctx, t)
	if level == accessActive || (level == accessOpen && s.db == nil) {
		name := u.Username
		if t.ID != "" {
			name = strings.TrimPrefix(t.Namespace, "u-")
		}
		var namespace string
		var err error
		if !mutation && level == accessActive {
			namespace, err = s.ensureCached(ctx, name, t)
		} else {
			namespace, err = s.ensureNow(ctx, t, name)
		}
		if err != nil {
			return ctx, u, denied("UNAVAILABLE", "tenant is unavailable")
		}
		u.Namespace = namespace
	}
	return ctx, u, nil
}

// withGroup records in the context the group a request acts under. An empty ID selects the
// tenant's default group. A caller outside the group receives the same error as a missing group.
func (s server) withGroup(ctx context.Context, u api.UserInfo, id string) (context.Context, error) {
	if s.db == nil {
		return ctx, denied("UNAVAILABLE", "persistent storage is unavailable")
	}
	g, err := s.db.SelectGroup(ctx, u.TenantID, id)
	if errors.Is(err, sql.ErrNoRows) {
		if id == "" {
			return ctx, denied("NOT_FOUND", "no default group")
		}
		return ctx, denied("NOT_FOUND", "group not found")
	}
	if err != nil {
		return ctx, err
	}
	return config.WithGroup(ctx, g), nil
}

// groupRequest resolves the group a request names with `group`, or the caller's default group.
func (s server) groupRequest(r *http.Request, u api.UserInfo) (context.Context, error) {
	return s.withGroup(r.Context(), u, r.URL.Query().Get("group"))
}

// submitGroup selects the group a new workload is charged to and refuses the submission while
// prepaid billing holds that group.
func submitGroup[T any](ctx context.Context, s server, u api.UserInfo, id string, run func(context.Context) (T, error)) (T, error) {
	var out T
	ctx, err := s.withGroup(ctx, u, id)
	if err != nil {
		return out, err
	}
	id = config.Group(ctx).ID
	err = s.db.WithGroupSubmissionLock(ctx, id, func(ctx context.Context) error {
		ctx, err := s.withGroup(ctx, u, id)
		if err != nil {
			return err
		}
		group := config.Group(ctx)
		if group.Status == "archived" {
			return denied("CONFLICT", "group is archived")
		}
		if state := group.BillingState; s.billingMode() == "prepaid" && (state == "suspended" || state == "warning" && s.cfg.Billing.BlockDuringWarning) {
			return denied("PAYMENT_REQUIRED", "group has an outstanding balance")
		}
		if err := s.tenants.EnsureGroupQueue(ctx, u.Namespace, group); err != nil {
			return denied("UNAVAILABLE", "group queue is unavailable")
		}
		out, err = run(ctx)
		return err
	})
	return out, err
}

func (s server) auditWorkload(ctx context.Context, u api.UserInfo, method, path string) {
	switch method {
	case http.MethodPost, http.MethodDelete, http.MethodPatch:
	default:
		return
	}
	kind, resource, _ := strings.Cut(path, "/")
	switch kind {
	case "jobs", "devpods", "workflows":
	default:
		return
	}
	action := "workload.create"
	if method == http.MethodDelete {
		action = "workload.delete"
	}
	if kind == "workflows" && method == http.MethodPost {
		if name, operation, _ := strings.Cut(resource, "/"); name != "" && operation == "terminate" {
			action = "workload.terminate"
		}
	}
	if kind == "devpods" {
		switch {
		case method == http.MethodPatch:
			action = "workload.resize"
		case strings.HasSuffix(path, "/start"):
			action = "workload.start"
		case strings.HasSuffix(path, "/stop"):
			action = "workload.stop"
		case method == http.MethodPost && path != "devpods":
			return
		}
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	if err := s.db.Audit(ctx, u.Username, action, u.Namespace+"/"+path, "{}"); err != nil {
		slog.Error("record workload audit event", "error", err)
	}
}

func mutation(method string) bool {
	return method != http.MethodGet && method != http.MethodHead && method != http.MethodOptions
}

func tenantActive(status string) error {
	switch status {
	case "active":
		return nil
	case "pending_approval":
		return denied("TENANT_PENDING_APPROVAL", "tenant approval required")
	default:
		return denied("TENANT_SUSPENDED", "tenant is suspended")
	}
}

func (s server) login(w http.ResponseWriter, r *http.Request) error {
	next := "/"
	if v := r.URL.Query().Get("next"); v != "" {
		var ok bool
		if next, ok = auth.RelativePath(v); !ok {
			return invalid("next must be a relative path")
		}
	}
	origin := auth.Origin(r, s.cfg.Web.PublicURL)
	state, location, err := s.auth.Login(origin, next)
	if err != nil {
		return denied("UNAVAILABLE", "browser login is unavailable")
	}
	w.Header().Set("Cache-Control", "no-store")
	auth.Cookie(w, auth.LoginCookie, s.signer.Seal("oidc-login", state), "/auth/callback", "", strings.HasPrefix(origin, "https://"), 300)
	http.Redirect(w, r, location, http.StatusFound)
	return nil
}

func (s server) callback(w http.ResponseWriter, r *http.Request) error {
	origin := auth.Origin(r, s.cfg.Web.PublicURL)
	secure := strings.HasPrefix(origin, "https://")
	w.Header().Set("Cache-Control", "no-store")
	cookie, err := r.Cookie(auth.LoginCookie)
	auth.Cookie(w, auth.LoginCookie, "", "/auth/callback", "", secure, -1)
	var state auth.LoginState
	q := r.URL.Query()
	if err != nil || !s.signer.Open("oidc-login", cookie.Value, &state) || state.Expires <= time.Now().Unix() ||
		subtle.ConstantTimeCompare([]byte(state.State), []byte(q.Get("state"))) != 1 || q.Get("code") == "" {
		return denied("UNAUTHENTICATED", "invalid OAuth callback")
	}
	next, ok := auth.RelativePath(state.Next)
	if !ok {
		return invalid("invalid redirect path")
	}
	exchangeCtx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	u, err := s.auth.Exchange(exchangeCtx, origin, q.Get("code"), state)
	if err != nil {
		return denied("UNAUTHENTICATED", "OIDC authentication failed")
	}
	t, err := s.identify(r.Context(), u)
	if err != nil {
		return denied("UNAVAILABLE", "tenant is unavailable")
	}
	if t.Status == "suspended" {
		// A suspended tenant cannot mint new sessions: the login stops here.
		return denied("TENANT_SUSPENDED", "tenant is suspended")
	}
	const ttl = 12 * time.Hour
	token, err := s.db.NewSession(r.Context(), t.ID, u.Groups, time.Now().Add(ttl))
	if err != nil {
		return err
	}
	auth.Cookie(w, auth.SessionCookie, token, "/", "", secure, int(ttl.Seconds()))
	http.Redirect(w, r, next, http.StatusFound)
	return nil
}

func (s server) logout(w http.ResponseWriter, r *http.Request) error {
	origin := auth.Origin(r, s.cfg.Web.PublicURL)
	if c, err := r.Cookie(auth.SessionCookie); err == nil {
		if !auth.SameOrigin(r, origin) {
			return denied("FORBIDDEN", "cross-origin session request denied")
		}
		if err := s.db.RevokeSession(r.Context(), c.Value); err != nil {
			return err
		}
	}
	auth.Cookie(w, auth.SessionCookie, "", "/", "", strings.HasPrefix(origin, "https://"), -1)
	w.WriteHeader(http.StatusNoContent)
	return nil
}

type appGrant struct {
	TenantID  string
	SessionID string
	Host      string
	Name      string
	Port      string
	Next      string
	Expires   int64
	GrantID   string `json:",omitempty"`
}

func (s server) appDomain() string { return strings.TrimPrefix(s.cfg.Web.ProxyWildcardDomain, "*.") }

func (s server) appScheme(r *http.Request) string {
	if strings.HasPrefix(auth.Origin(r, s.cfg.Web.PublicURL), "http://") {
		return "http"
	}
	return "https"
}

func (s server) appHost(host string) bool {
	host = hostName(host)
	domain := s.appDomain()
	return domain != "" && strings.HasSuffix(host, "."+domain)
}

func hostName(host string) string {
	if name, _, err := net.SplitHostPort(host); err == nil {
		host = name
	}
	return strings.ToLower(host)
}

func (s server) appRedirect(w http.ResponseWriter, r *http.Request) error {
	c, err := r.Cookie(auth.SessionCookie)
	if err != nil {
		return denied("UNAUTHENTICATED", "valid browser session required")
	}
	t, _, err := s.db.Session(r.Context(), c.Value)
	if err != nil {
		return denied("UNAUTHENTICATED", "valid browser session required")
	}
	if err := tenantActive(t.Status); err != nil {
		return err
	}
	q := r.URL.Query()
	name, portString := q.Get("devpod"), q.Get("port")
	port, err := strconv.Atoi(portString)
	if err != nil || port < 1024 || port > 65535 || strconv.Itoa(port) != portString || !config.IsLabel(name) {
		return invalid("invalid DevPod or port")
	}
	next := q.Get("path")
	if next == "" {
		next = "/"
	}
	next, ok := auth.RelativePath(next)
	if !ok {
		return invalid("invalid app path")
	}
	if _, err := s.jobs.DevPods.GetDevPod(r.Context(), t.Namespace, name); err != nil {
		return err
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	if s.appDomain() == "" {
		http.Redirect(w, r, "/api/v1/devpods/"+name+"/proxy/"+portString+next, http.StatusFound)
		return nil
	}
	namespaceSuffix := strings.TrimPrefix(t.Namespace, "u-")
	label := portString + "--" + name + "--" + namespaceSuffix
	if len(label) > 63 || strings.Contains(name, "--") || strings.Contains(namespaceSuffix, "--") {
		key := sha256.Sum256([]byte(name + "\x00" + t.Namespace))
		label = portString + "--" + hex.EncodeToString(key[:16])
	}
	host := label + "." + s.appDomain()
	scheme := s.appScheme(r)
	sessionID, err := store.SessionHash(c.Value)
	if err != nil {
		return denied("UNAUTHENTICATED", "valid browser session required")
	}
	var grantID [16]byte
	if _, err := rand.Read(grantID[:]); err != nil {
		return err
	}
	grant := appGrant{TenantID: t.ID, SessionID: sessionID, Host: host, Name: name, Port: portString, Next: next,
		Expires: time.Now().Add(30 * time.Second).Unix(), GrantID: hex.EncodeToString(grantID[:])}
	http.Redirect(w, r, scheme+"://"+host+"/.heph/app-login?token="+url.QueryEscape(s.signer.Seal("app-login", grant)), http.StatusFound)
	return nil
}

func (s server) serveApp(w http.ResponseWriter, r *http.Request) {
	if err := s.handleApp(w, r); err != nil {
		respondError(w, r, err)
	}
}

// appLoginGrantHash keys the redeemed-grant row. The seal is deterministic, so the same URL
// always hashes the same way and a replay hits the recorded row.
func appLoginGrantHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func (s server) handleApp(w http.ResponseWriter, r *http.Request) error {
	var grant appGrant
	if s.db == nil {
		return denied("NOT_FOUND", "app proxy unavailable")
	}
	login := r.URL.Path == "/.heph/app-login"
	var loginToken string
	if login {
		loginToken = r.URL.Query().Get("token")
		if r.Method != http.MethodGet || loginToken == "" || !s.signer.Open("app-login", loginToken, &grant) {
			return denied("UNAUTHENTICATED", "valid app grant required")
		}
	} else {
		cookie, err := r.Cookie(auth.AppCookie)
		if err != nil || !s.signer.Open("app-session", cookie.Value, &grant) {
			return denied("UNAUTHENTICATED", "valid app session required")
		}
	}
	if grant.Expires <= time.Now().Unix() || grant.Host != hostName(r.Host) {
		return denied("UNAUTHENTICATED", "invalid app session")
	}
	// The proxy is only alive while the browser session that minted it is. A grant from
	// before this deploy carries no session and fails closed; logout deletes the session row,
	// which is what kills the hour-long app session.
	alive, err := s.db.SessionAlive(r.Context(), grant.SessionID)
	if err != nil {
		return err
	}
	if !alive {
		return denied("UNAUTHENTICATED", "the browser session that started this app is gone")
	}
	t, err := s.db.Tenant(r.Context(), grant.TenantID)
	if err != nil {
		return err
	}
	if err := tenantActive(t.Status); err != nil {
		return err
	}
	scheme := s.appScheme(r)
	if login {
		// One-time consumption, after the expiry, host and tenant checks: the deterministic
		// seal makes a replay identical, so the recorded grant hash refuses it. Grants minted
		// by replicas running the old build are absent here and refused.
		redeemed, err := s.db.RedeemAppLoginGrant(r.Context(), appLoginGrantHash(loginToken), grant.TenantID, grant.Expires)
		if err != nil {
			return err
		}
		if !redeemed {
			return denied("CONFLICT", "app grant was already used")
		}
		next, ok := auth.RelativePath(grant.Next)
		if !ok {
			return invalid("invalid app path")
		}
		grant.Next = ""
		grant.Expires = time.Now().Add(time.Hour).Unix()
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		auth.Cookie(w, auth.AppCookie, s.signer.Seal("app-session", grant), "/", "", scheme == "https", 3600)
		http.Redirect(w, r, next, http.StatusFound)
		return nil
	}
	if mutation(r.Method) && !auth.SameOrigin(r, scheme+"://"+grant.Host) {
		return denied("FORBIDDEN", "cross-origin app request denied")
	}
	r.SetPathValue("name", grant.Name)
	r.SetPathValue("port", grant.Port)
	r.SetPathValue("rest", strings.TrimPrefix(r.URL.Path, "/"))
	r = r.WithContext(config.WithGovernance(r.Context(), t))
	return s.proxyDevPod(w, r, s.user(t, nil), "")
}
