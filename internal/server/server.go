package server

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	chimw "github.com/go-chi/chi/v5/middleware"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/auth"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/billing"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/directory"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/k8s"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/proxy"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/store"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/tenant"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/webui"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	apie "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
)

type server struct {
	cfg            *config.Config
	auth           *auth.Verifier
	tenants        *tenant.Reconciler
	jobs           *k8s.Services
	collector      metricCollector
	logs           proxy.Source
	interactive    proxy.Interactive
	forwards       *forwardPool
	db             *store.Store
	directory      directory.Directory
	identities     *identityCache
	ensures        *ensureCache
	ensureTTL      time.Duration
	signer         *auth.Signer
	streamShutdown context.Context
	browseSlots    chan struct{}
	metricSlots    chan struct{}
}

type handler func(http.ResponseWriter, *http.Request, api.UserInfo, string) error

type Options struct {
	Store          *store.Store
	Directory      directory.Directory
	WebFS          fs.FS
	StreamShutdown context.Context
	// EnsureTTL is how long a read request's reconciled namespace is remembered. Zero selects
	// the default of 30 seconds.
	EnsureTTL time.Duration
}

func New(cfg *config.Config, verifier *auth.Verifier, tenants *tenant.Reconciler, jobs *k8s.Services, logs proxy.Source, interactive proxy.Interactive, options ...Options) http.Handler {
	var opts Options
	if len(options) > 0 {
		opts = options[0]
	}
	var collector metricCollector
	if jobs != nil {
		collector = jobs.Transfers
	}
	if opts.EnsureTTL <= 0 {
		opts.EnsureTTL = defaultEnsureTTL
	}
	s := server{cfg: cfg, auth: verifier, tenants: tenants, jobs: jobs, collector: collector, logs: logs, interactive: interactive,
		streamShutdown: opts.StreamShutdown,
		browseSlots:    make(chan struct{}, 4), metricSlots: make(chan struct{}, 4),
		db: opts.Store, directory: opts.Directory, identities: &identityCache{}, ensures: &ensureCache{},
		ensureTTL: opts.EnsureTTL, signer: auth.NewSigner(cfg.Web.SigningKey, cfg.Web.PreviousSigningKeys...)}
	if dialer, ok := interactive.(proxy.ForwardDialer); ok {
		// Shared DevPod tunnels: the sweep stops with the stream shutdown context.
		s.forwards = newForwardPool(dialer)
		sweepCtx := opts.StreamShutdown
		if sweepCtx == nil {
			sweepCtx = context.Background()
		}
		go s.forwards.run(sweepCtx, forwardSweepInterval)
	}
	mux := &routes{chi.NewRouter()}
	// Compress the JSON APIs and the embedded frontend. The content-type allowlist leaves every
	// stream untouched: event streams and log tails pass through byte for byte. The DevPod app
	// proxy is exempt by construction rather than by an opt-out the proxied response could
	// forget: an upstream that announces HTML in an informational response latches the
	// compressor before its final headers arrive, and ranged responses must never be wrapped.
	compressor := chimw.Compress(5, "application/json", "text/html", "text/css", "text/javascript", "application/javascript", "image/svg+xml")
	mux.Use(func(next http.Handler) http.Handler {
		compressed := compressor(next)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if isAppProxy(r.URL.Path) {
				next.ServeHTTP(w, r)
				return
			}
			compressed.ServeHTTP(w, r)
		})
	})
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		write(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	mux.HandleFunc("GET /api/v1/auth/config", func(w http.ResponseWriter, r *http.Request) {
		write(w, http.StatusOK, api.AuthConfigResponse{IssuerURL: cfg.Auth.IssuerURL, ClientID: cfg.Auth.ClientID})
	})
	mux.HandleFunc("GET /api/v1/me", s.protect(accessOpen, s.me))
	mux.HandleFunc("GET /api/v1/flavors", s.protect(accessActiveNoEnsure, s.flavors))
	mux.HandleFunc("GET /api/v1/images", s.protect(accessActiveNoEnsure, s.images))
	mux.HandleFunc("GET /api/v1/datasets", s.protect(accessActiveNoEnsure, s.datasets))
	mux.HandleFunc("GET /api/v1/quota", s.protect(accessActive, s.quota))
	mux.HandleFunc("GET /api/v1/jobs", s.protect(accessActive, s.list))
	mux.HandleFunc("GET /api/v1/job-history", s.protect(accessPending, s.jobHistory))
	mux.HandleFunc("GET /api/v1/job-history/{uid}", s.protect(accessPending, s.jobHistory))
	mux.HandleFunc("GET /api/v1/job-history/{uid}/metrics", s.protect(accessPending, s.jobHistoryMetrics))
	mux.HandleFunc("POST /api/v1/jobs", s.protect(accessActive, s.submit))
	mux.HandleFunc("GET /api/v1/jobs/{name}", s.protect(accessActive, s.get))
	mux.HandleFunc("DELETE /api/v1/jobs/{name}", s.protect(accessActive, s.delete))
	mux.HandleFunc("GET /api/v1/jobs/{name}/logs", s.protect(accessActive, s.jobLogs))
	mux.HandleFunc("GET /api/v1/jobs/{name}/wait", s.protect(accessActive, s.jobWait))
	s.registerComputeRoutes(mux)
	s.registerMetrics(mux)
	s.registerRemoteMCP(mux)
	s.registerPhase4(mux)
	s.registerPlatform(mux)
	s.registerData(mux)
	s.registerGitCredentials(mux)
	s.registerArtifacts(mux)
	s.registerGroups(mux)
	s.registerRuntimeSettings(mux)
	mux.HandleFunc("GET /api/v1/storage-classes", s.protect(accessActiveNoEnsure, s.storageClasses))
	s.registerTokens(mux)
	mux.HandleFunc("GET /api/v1/volumes", s.protect(accessActive, s.listVolumes))
	mux.HandleFunc("POST /api/v1/volumes", s.protect(accessActive, s.createVolume))
	mux.HandleFunc("PATCH /api/v1/volumes/{name}", s.protect(accessActive, s.resizeVolume))
	mux.HandleFunc("DELETE /api/v1/volumes/{name}", s.protect(accessActive, s.deleteVolume))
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

// isAppProxy reports whether the path streams a DevPod app through the mux's proxy routes,
// which must never see the response compressor.
func isAppProxy(path string) bool {
	rest, found := strings.CutPrefix(path, "/api/v1/devpods/")
	if !found {
		return false
	}
	_, route, _ := strings.Cut(rest, "/")
	return strings.HasPrefix(route, "proxy/")
}

// protect admits a handler at a declared access level.
func (s server) protect(level access, next handler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if err := s.authorize(w, r, level, next); err != nil {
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

func (s server) flavors(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	out, err := s.doFlavors(r.Context(), u)
	return storageResult(w, http.StatusOK, out, err)
}

func (s server) doFlavors(ctx context.Context, u api.UserInfo) ([]api.FlavorInfo, error) {
	catalog, err := store.ResolveCatalog(ctx, s.db, s.cfg)
	if err != nil {
		return *new([]api.FlavorInfo), err
	}
	rates, currency := s.cfg.Billing.RateCard, s.cfg.Billing.Currency
	if catalog.Version != 0 {
		version, err := s.db.RateVersion(ctx, catalog.Version)
		if err != nil {
			return nil, err
		}
		rates, currency = version.UnitRates, version.Currency
	}
	flavors := slices.Clone(catalog.Flavors)
	for i := range flavors {
		f := &flavors[i]
		f.RateCurrency = currency
		if f.SupportedKinds == nil {
			f.SupportedKinds = []string{}
		}
		if f.HourlyRateMicros != nil {
			f.EstimatedHourlyRateMicros = f.HourlyRateMicros
			continue
		}
		cpu, cpuErr := resource.ParseQuantity(f.CPU)
		memory, memoryErr := resource.ParseQuantity(f.Memory)
		card := f.CardMemoryMiB
		if card == 0 {
			card = s.cfg.Billing.CardMemoryMiB
		}
		gpu, gpuErr := billing.FractionalGPU(int64(f.GPU), int64(f.GPUMemMiB), int64(f.GPUCores), card)
		if cpuErr == nil && memoryErr == nil && gpuErr == nil {
			hourly := int64(cpu.AsApproximateFloat64()*float64(rates.CPUCoreHourMicros) +
				memory.AsApproximateFloat64()/float64(1<<30)*float64(rates.MemoryGiBHourMicros) + gpu*float64(rates.GPUHourMicros))
			f.EstimatedHourlyRateMicros = &hourly
		}
	}
	return flavors, nil
}

func (s server) images(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	out, err := s.doImages(r.Context(), u)
	return storageResult(w, http.StatusOK, out, err)
}

func (s server) doImages(ctx context.Context, u api.UserInfo) ([]api.ImageInfo, error) {
	catalog, err := store.ResolveCatalog(ctx, s.db, s.cfg)
	if err != nil {
		return *new([]api.ImageInfo), err
	}
	values := make([]api.ImageInfo, len(catalog.Images))
	for i, image := range catalog.Images {
		values[i] = api.ImageInfo{Name: image.Name, Image: image.Image, Description: image.Description, DefaultPorts: slices.Clone(image.DefaultPorts)}
	}
	return values, nil
}

func (s server) datasets(w http.ResponseWriter, r *http.Request, user api.UserInfo, _ string) error {
	ctx, err := s.groupRequest(r, user)
	if err != nil {
		return err
	}
	out, err := s.doDatasets(ctx)
	return storageResult(w, http.StatusOK, out, err)
}

func (s server) doDatasets(ctx context.Context) ([]api.DatasetInfo, error) {
	values := []api.DatasetInfo{}
	for _, d := range s.cfg.GroupDatasets(config.Group(ctx)) {
		values = append(values, d.DatasetInfo)
	}
	return values, nil
}

func (s server) quota(w http.ResponseWriter, r *http.Request, user api.UserInfo, _ string) error {
	ctx, err := s.groupRequest(r, user)
	if err != nil {
		return err
	}
	out, err := s.doQuota(ctx, user)
	return storageResult(w, http.StatusOK, out, err)
}

func (s server) doQuota(ctx context.Context, user api.UserInfo) (api.QuotaResponse, error) {
	return s.jobs.Observer.GetQuota(ctx, user.Namespace, config.Group(ctx).ID)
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
	out, err := s.doJobs(r.Context(), user, api.JobListOptions{
		History: r.URL.Query().Get("history") == "true",
		After:   r.URL.Query().Get("after"), Group: r.URL.Query().Get("group"),
		Limit: limit, Status: r.URL.Query().Get("status"),
	})
	return storageResult(w, http.StatusOK, out, err)
}

func (s server) doJobs(ctx context.Context, user api.UserInfo, options api.JobListOptions) ([]api.JobInfo, error) {
	if options.Limit < 0 {
		return nil, invalid("limit must be non-negative")
	}
	if options.History {
		return s.jobsWithHistory(ctx, user, options)
	}
	if options.After != "" || options.Group != "" {
		return nil, invalid("after and group require history")
	}
	return s.jobs.Jobs.ListJobs(ctx, user.Namespace, options)
}

func (s server) submit(w http.ResponseWriter, r *http.Request, user api.UserInfo, token string) error {
	var req api.SubmitJobRequest
	maxBytes := int64(s.db.EffectiveSettings(r.Context(), s.cfg).Server.MaxPatchBytes)*6 + 65536
	if err := readNamedRequest(w, r, maxBytes, &req, "job request"); err != nil {
		return err
	}
	var gitUsername string
	if gitToken := r.Header.Get("X-Heph-Git-Token"); gitToken != "" {
		token = gitToken
		gitUsername = r.Header.Get("X-Heph-Git-Username")
	}
	out, err := s.doSubmit(r.Context(), user, req, token, gitUsername)
	return storageResult(w, http.StatusCreated, out, err)
}

func (s server) doSubmit(ctx context.Context, user api.UserInfo, req api.SubmitJobRequest, token, gitUsername string) (api.JobInfo, error) {
	return submitGroup(ctx, s, user, req.Group, func(ctx context.Context) (api.JobInfo, error) {
		return mutateTenantStorage(ctx, s, user.Namespace, func() (api.JobInfo, error) {
			return s.jobs.Jobs.SubmitJob(ctx, user.Namespace, req, token, gitUsername)
		})
	})
}

func (s server) get(w http.ResponseWriter, r *http.Request, user api.UserInfo, _ string) error {
	name := r.PathValue("name")
	out, err := s.doGetJob(api.WithExpectedJobUID(r.Context(), r.URL.Query().Get("uid")), user, name)
	return storageResult(w, http.StatusOK, out, err)
}

func (s server) doGetJob(ctx context.Context, user api.UserInfo, name string) (api.JobInfo, error) {
	result, err := s.jobs.Jobs.GetJob(ctx, user.Namespace, name)
	if uid := api.ExpectedJobUID(ctx); err == nil && uid != "" && result.UID != uid {
		return api.JobInfo{}, denied("CONFLICT", "Job instance changed")
	}
	return result, err
}

func (s server) delete(w http.ResponseWriter, r *http.Request, user api.UserInfo, _ string) error {
	name := r.PathValue("name")
	err := s.doCancel(r.Context(), user, name, r.URL.Query().Get("uid"))
	return storageResult(w, http.StatusNoContent, nil, err)
}

func (s server) doCancel(ctx context.Context, user api.UserInfo, name, expectedUID string) error {
	err := s.jobs.Jobs.DeleteJob(ctx, user.Namespace, name, expectedUID)
	return err
}

func (s server) jobLogs(w http.ResponseWriter, r *http.Request, user api.UserInfo, _ string) error {
	follow, tail, err := logOptions(r)
	if err != nil {
		return err
	}
	q := r.URL.Query()
	pod := q.Get("pod")
	records := q.Get("format") == "records"
	if records && (pod == "" && q.Get("pod_uid") == "" || q.Has("tail_lines")) {
		return invalid("record logs require one pod and no tail_lines")
	}
	pods, source, err := s.resolveJobLogs(r.Context(), user, r.PathValue("name"), q)
	if err != nil {
		return err
	}
	for _, snapshots := range source.archive {
		for _, snapshot := range snapshots {
			if snapshot.Truncated {
				w.Header().Set("X-Heph-Log-Snapshot-Truncated", "true")
			}
		}
	}
	if records {
		if len(pods) != 1 {
			return invalid("record logs require one Pod UID")
		}
		stream, release := s.streamRequest(r)
		defer release()
		return proxy.WriteLogRecords(w, stream, source, user.Namespace, pods[0], follow, q.Get("cursor"))
	}
	s.logs = source
	return s.writeLogs(w, r, user.Namespace, pods, proxy.DevContainer, follow, tail)
}

func (s server) writeLogs(w http.ResponseWriter, r *http.Request, namespace string, pods []string, container string, follow bool, tail int64) error {
	if follow {
		stream, release := s.streamRequest(r)
		defer release()
		r = stream
	}
	return proxy.WriteContainer(w, r, s.logs, namespace, pods, container, follow, tail)
}

func (s server) streamRequest(r *http.Request) (*http.Request, func()) {
	ctx, release := cancelOn(r.Context(), s.streamShutdown)
	return r.WithContext(ctx), release
}

func cancelOn(ctx, trigger context.Context) (context.Context, func()) {
	if trigger == nil {
		return ctx, func() {}
	}
	ctx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(trigger, cancel)
	if trigger.Err() != nil {
		cancel()
	}
	return ctx, func() {
		stop()
		cancel()
	}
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
	detail := publicError(err)
	if detail.Code == "INTERNAL" {
		slog.Error("API request failed", "method", r.Method, "path", r.URL.Path, "error", err)
	}

	status := http.StatusBadRequest
	switch detail.Code {
	case "INTERNAL":
		status = http.StatusInternalServerError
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
	case "UPLOAD_EXPIRED":
		status = http.StatusGone
	case "ALREADY_EXISTS", "NOT_READY", "CONFLICT", "DEV_POD_STOPPED":
		status = http.StatusConflict
	case "BAD_GATEWAY":
		status = http.StatusBadGateway
	}
	writeError(w, status, detail.Code, detail.Message)
}

func publicError(err error) api.Error {
	var detail api.Error
	switch {
	case errors.As(err, &detail):
		return detail
	case apie.IsServiceUnavailable(err):
		return api.Error{Code: "UNAVAILABLE", Message: err.Error()}
	case apie.IsNotFound(err):
		return api.Error{Code: "NOT_FOUND", Message: "resource not found"}
	case apie.IsAlreadyExists(err), apie.IsConflict(err):
		return api.Error{Code: "ALREADY_EXISTS", Message: "resource already exists or changed"}
	case apie.IsBadRequest(err), apie.IsInvalid(err):
		// Admission errors name their cause (name limits, DNS rules); keep the
		// 400 and cap the quoted message.
		message := err.Error()
		if len(message) > 300 {
			message = message[:300]
		}
		return api.Error{Code: "INVALID_ARGUMENT", Message: message}
	default:
		return api.Error{Code: "INTERNAL", Message: "request failed"}
	}
}
