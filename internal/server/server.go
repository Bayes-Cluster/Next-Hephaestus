package server

import (
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/auth"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/directory"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/k8s"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/proxy"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/store"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/tenant"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/webui"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	apie "k8s.io/apimachinery/pkg/api/errors"
)

type server struct {
	cfg         *config.Config
	auth        *auth.Verifier
	tenants     *tenant.Reconciler
	jobs        *k8s.Manager
	logs        proxy.Source
	interactive proxy.Interactive
	db          *store.Store
	directory   directory.Directory
	signer      *auth.Signer
}

type handler func(http.ResponseWriter, *http.Request, api.UserInfo, string) error

type Options struct {
	Store     *store.Store
	Directory directory.Directory
	WebFS     fs.FS
}

func New(cfg *config.Config, verifier *auth.Verifier, tenants *tenant.Reconciler, jobs *k8s.Manager, logs proxy.Source, interactive proxy.Interactive, options ...Options) http.Handler {
	var opts Options
	if len(options) > 0 {
		opts = options[0]
	}
	s := server{cfg: cfg, auth: verifier, tenants: tenants, jobs: jobs, logs: logs, interactive: interactive,
		db: opts.Store, directory: opts.Directory, signer: auth.NewSigner(cfg.Web.SigningKey, cfg.Web.PreviousSigningKeys...)}
	mux := &routes{chi.NewRouter()}
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		write(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	mux.HandleFunc("GET /api/v1/auth/config", func(w http.ResponseWriter, r *http.Request) {
		write(w, http.StatusOK, api.AuthConfigResponse{IssuerURL: cfg.Auth.IssuerURL, ClientID: cfg.Auth.ClientID})
	})
	mux.HandleFunc("GET /api/v1/me", s.protected(s.me))
	mux.HandleFunc("GET /api/v1/flavors", s.protected(s.flavors))
	mux.HandleFunc("GET /api/v1/images", s.protected(s.images))
	mux.HandleFunc("GET /api/v1/datasets", s.protected(s.datasets))
	mux.HandleFunc("GET /api/v1/quota", s.protected(s.quota))
	mux.HandleFunc("GET /api/v1/jobs", s.protected(s.list))
	mux.HandleFunc("POST /api/v1/jobs", s.protected(s.submit))
	mux.HandleFunc("GET /api/v1/jobs/{name}", s.protected(s.get))
	mux.HandleFunc("DELETE /api/v1/jobs/{name}", s.protected(s.delete))
	mux.HandleFunc("GET /api/v1/jobs/{name}/logs", s.protected(s.jobLogs))
	s.registerPhases(mux)
	s.registerMetrics(mux)
	s.registerRemoteMCP(mux)
	s.registerPhase4(mux)
	s.registerPlatform(mux)
	s.registerData(mux)
	s.registerArtifacts(mux)
	s.registerRuntimeSettings(mux)
	mux.HandleFunc("GET /api/v1/volumes", s.protected(s.listVolumes))
	mux.HandleFunc("POST /api/v1/volumes", s.protected(s.createVolume))
	mux.HandleFunc("PATCH /api/v1/volumes/{name}", s.protected(s.resizeVolume))
	mux.HandleFunc("DELETE /api/v1/volumes/{name}", s.protected(s.deleteVolume))
	web := webui.NewHandler(opts.WebFS)
	mux.NotFound(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/v1/") {
			writeError(w, http.StatusNotFound, "NOT_FOUND", "endpoint not found")
			return
		}
		web.ServeHTTP(w, r)
	})
	mux.MethodNotAllowed(func(w http.ResponseWriter, r *http.Request) {
		for _, method := range []string{"GET", "HEAD", "POST", "PUT", "PATCH", "DELETE", "OPTIONS"} {
			if mux.Match(chi.NewRouteContext(), method, r.URL.EscapedPath()) {
				w.Header().Add("Allow", method)
			}
		}
		if len(w.Header().Values("Allow")) == 0 {
			mux.NotFoundHandler().ServeHTTP(w, r)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/api/v1/") {
			writeError(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "method not allowed")
			return
		}
		w.WriteHeader(http.StatusMethodNotAllowed)
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.appHost(r.Host) {
			s.serveApp(w, r)
			return
		}
		mux.ServeHTTP(w, r)
	})
}

func (s server) protected(next handler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if err := s.authorize(w, r, next); err != nil {
			respondError(w, r, err)
		}
	}
}

type routes struct{ *chi.Mux }

func (m *routes) HandleFunc(pattern string, handler http.HandlerFunc) {
	method, path, ok := strings.Cut(pattern, " ")
	if !ok {
		path = pattern
	}
	wildcard := strings.HasSuffix(path, "/{rest...}")
	if wildcard {
		path = strings.TrimSuffix(path, "{rest...}") + "*"
	}
	handle := func(w http.ResponseWriter, r *http.Request) {
		r.Pattern = pattern
		params := chi.RouteContext(r.Context()).URLParams
		for i, key := range params.Keys {
			value := params.Values[i]
			if r.URL.RawPath != "" {
				value, _ = url.PathUnescape(value)
			}
			if key == "*" {
				key = "rest"
			}
			r.SetPathValue(key, value)
		}
		handler(w, r)
	}
	if !ok {
		m.Handle(path, http.HandlerFunc(handle))
		return
	}
	m.MethodFunc(method, path, handle)
	if method == http.MethodGet {
		m.MethodFunc(http.MethodHead, path, handle)
	}
}

func (s server) me(w http.ResponseWriter, _ *http.Request, user api.UserInfo, _ string) error {
	user.GravatarURL = gravatarURL(user.Email)
	write(w, http.StatusOK, user)
	return nil
}

func (s server) flavors(w http.ResponseWriter, r *http.Request, _ api.UserInfo, _ string) error {
	catalog, err := store.ResolveCatalog(r.Context(), s.db, s.cfg)
	if err != nil {
		return err
	}
	write(w, http.StatusOK, catalog.Flavors)
	return nil
}

func (s server) images(w http.ResponseWriter, r *http.Request, _ api.UserInfo, _ string) error {
	catalog, err := store.ResolveCatalog(r.Context(), s.db, s.cfg)
	if err != nil {
		return err
	}
	values := make([]api.ImageInfo, len(catalog.Images))
	for i, image := range catalog.Images {
		values[i] = api.ImageInfo{Name: image.Name, Image: image.Image, Description: image.Description, DefaultPorts: slices.Clone(image.DefaultPorts)}
	}
	write(w, http.StatusOK, values)
	return nil
}

func (s server) datasets(w http.ResponseWriter, r *http.Request, user api.UserInfo, _ string) error {
	values := []api.DatasetInfo{}
	for _, d := range s.cfg.TenantDatasets(r.Context(), user.Groups) {
		values = append(values, d.DatasetInfo)
	}
	write(w, http.StatusOK, values)
	return nil
}

func (s server) quota(w http.ResponseWriter, r *http.Request, user api.UserInfo, _ string) error {
	result, err := s.jobs.GetQuota(r.Context(), user.Namespace)
	if err == nil {
		write(w, http.StatusOK, result)
	}
	return err
}

func (s server) list(w http.ResponseWriter, r *http.Request, user api.UserInfo, _ string) error {
	limit := 0
	if value := r.URL.Query().Get("limit"); value != "" {
		var err error
		limit, err = strconv.Atoi(value)
		if err != nil || limit < 1 {
			return invalid("limit must be a positive integer")
		}
	}
	result, err := s.jobs.ListJobs(r.Context(), user.Namespace, limit)
	if err == nil {
		write(w, http.StatusOK, result)
	}
	return err
}

func (s server) submit(w http.ResponseWriter, r *http.Request, user api.UserInfo, token string) error {
	body := http.MaxBytesReader(w, r.Body, int64(s.db.EffectiveSettings(r.Context(), s.cfg).Server.MaxPatchBytes)*6+65536)
	defer body.Close()
	dec := json.NewDecoder(body)
	dec.DisallowUnknownFields()
	var req api.SubmitJobRequest
	if err := dec.Decode(&req); err != nil {
		return invalid("invalid job request: " + err.Error())
	}
	if err := dec.Decode(new(any)); !errors.Is(err, io.EOF) {
		return invalid("job request must contain one JSON object")
	}
	var gitUsername string
	if gitToken := r.Header.Get("X-Heph-Git-Token"); gitToken != "" {
		token = gitToken
		gitUsername = r.Header.Get("X-Heph-Git-Username")
	}
	result, err := mutateTenantStorage(r.Context(), s, user.Namespace, func() (api.JobInfo, error) {
		return s.jobs.SubmitJob(r.Context(), user.Namespace, user.Groups, req, token, gitUsername)
	})
	if err == nil {
		write(w, http.StatusCreated, result)
	}
	return err
}

func (s server) get(w http.ResponseWriter, r *http.Request, user api.UserInfo, _ string) error {
	result, err := s.jobs.GetJob(r.Context(), user.Namespace, r.PathValue("name"))
	if err == nil {
		write(w, http.StatusOK, result)
	}
	return err
}

func (s server) delete(w http.ResponseWriter, r *http.Request, user api.UserInfo, _ string) error {
	err := s.jobs.DeleteJob(r.Context(), user.Namespace, r.PathValue("name"))
	if err == nil {
		w.WriteHeader(http.StatusNoContent)
	}
	return err
}

func (s server) jobLogs(w http.ResponseWriter, r *http.Request, user api.UserInfo, _ string) error {
	follow, tail, err := logOptions(r)
	if err != nil {
		return err
	}
	job, err := s.jobs.GetJob(r.Context(), user.Namespace, r.PathValue("name"))
	if err != nil {
		return err
	}
	var pods []string
	pod := r.URL.Query().Get("pod")
	for _, p := range job.Pods {
		if pod == "" || pod == p.Name {
			pods = append(pods, p.Name)
		}
	}
	if len(pods) == 0 {
		return api.Error{Code: "NOT_FOUND", Message: "no matching job pod"}
	}
	return proxy.Write(w, r, s.logs, user.Namespace, pods, follow, tail)
}

func logOptions(r *http.Request) (bool, int64, error) {
	q := r.URL.Query()
	follow := false
	switch q.Get("follow") {
	case "", "false":
	case "true":
		follow = true
	default:
		return false, 0, invalid("follow must be true or false")
	}
	tail := int64(api.DefaultTailLines)
	if value := q.Get("tail_lines"); value != "" {
		var err error
		tail, err = strconv.ParseInt(value, 10, 64)
		if err != nil || tail < 0 {
			return false, 0, invalid("tail_lines must be a non-negative integer")
		}
	}
	return follow, tail, nil
}

func invalid(message string) error { return api.Error{Code: "INVALID_ARGUMENT", Message: message} }

func write(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	write(w, status, api.ErrorResponse{Error: api.Error{Code: code, Message: message}})
}

func respondError(w http.ResponseWriter, r *http.Request, err error) {
	var detail api.Error
	switch {
	case errors.As(err, &detail):
		status := http.StatusBadRequest
		switch detail.Code {
		case "FORBIDDEN", "TENANT_PENDING_APPROVAL", "TENANT_SUSPENDED", "QUOTA_EXCEEDED":
			status = http.StatusForbidden
		case "UNAUTHENTICATED":
			status = http.StatusUnauthorized
		case "PAYMENT_REQUIRED", "INSUFFICIENT_BALANCE", "BILLING_HOLD":
			status = http.StatusPaymentRequired
		case "UNAVAILABLE":
			status = http.StatusServiceUnavailable
		case "NOT_FOUND":
			status = http.StatusNotFound
		case "ALREADY_EXISTS", "NOT_READY", "CONFLICT", "DEV_POD_STOPPED":
			status = http.StatusConflict
		case "BAD_GATEWAY":
			status = http.StatusBadGateway
		}
		writeError(w, status, detail.Code, detail.Message)
	case apie.IsNotFound(err):
		writeError(w, http.StatusNotFound, "NOT_FOUND", "resource not found")
	case apie.IsAlreadyExists(err), apie.IsConflict(err):
		writeError(w, http.StatusConflict, "ALREADY_EXISTS", "resource already exists or changed")
	case apie.IsBadRequest(err), apie.IsInvalid(err):
		writeError(w, http.StatusBadRequest, "INVALID_ARGUMENT", "Kubernetes rejected the request")
	default:
		slog.Error("API request failed", "method", r.Method, "path", r.URL.Path, "error", err)
		writeError(w, http.StatusInternalServerError, "INTERNAL", "request failed")
	}
}
