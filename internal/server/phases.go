package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/auth"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/proxy"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	"github.com/gorilla/websocket"
	"k8s.io/client-go/tools/remotecommand"
)

func (s server) registerPhases(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/v1/devpods", s.protected(s.createDevPod))
	mux.HandleFunc("GET /api/v1/devpods", s.protected(s.listDevPods))
	mux.HandleFunc("GET /api/v1/devpods/{name}", s.protected(s.getDevPod))
	mux.HandleFunc("DELETE /api/v1/devpods/{name}", s.protected(s.deleteDevPod))
	mux.HandleFunc("GET /api/v1/devpods/{name}/exec", s.protected(s.execDevPod))
	mux.HandleFunc("POST /api/v1/devpods/{name}/exec", s.protected(s.runDevPod))
	mux.HandleFunc("POST /api/v1/devpods/{name}/stop", s.protected(s.stopDevPod))
	mux.HandleFunc("POST /api/v1/devpods/{name}/start", s.protected(s.startDevPod))
	mux.HandleFunc("POST /api/v1/devpods/{name}/sync", s.protected(s.syncDevPod))
	mux.HandleFunc("PATCH /api/v1/devpods/{name}", s.protected(s.updateDevPod))
	mux.HandleFunc("/api/v1/devpods/{name}/proxy/{port}", s.protected(s.proxyDevPod))
	mux.HandleFunc("/api/v1/devpods/{name}/proxy/{port}/{rest...}", s.protected(s.proxyDevPod))
	mux.HandleFunc("POST /api/v1/workflows", s.protected(s.submitWorkflow))
	mux.HandleFunc("GET /api/v1/workflows", s.protected(s.listWorkflows))
	mux.HandleFunc("GET /api/v1/workflows/{name}", s.protected(s.getWorkflow))
	mux.HandleFunc("GET /api/v1/workflows/{name}/logs", s.protected(s.workflowLogs))
	mux.HandleFunc("POST /api/v1/workflows/{name}/terminate", s.protected(s.terminateWorkflow))
	mux.HandleFunc("DELETE /api/v1/workflows/{name}", s.protected(s.deleteWorkflow))
	mux.HandleFunc("GET /api/v1/usage", s.protected(s.usage))
}

func readRequest(w http.ResponseWriter, r *http.Request, maxBytes int64, dst any) error {
	body := http.MaxBytesReader(w, r.Body, maxBytes)
	defer body.Close()
	dec := json.NewDecoder(body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return invalid("invalid request: " + err.Error())
	}
	if err := dec.Decode(new(any)); !errors.Is(err, io.EOF) {
		return invalid("request must contain one JSON object")
	}
	return nil
}

func (s server) createDevPod(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	var req api.CreateDevPodRequest
	if err := readRequest(w, r, 65536, &req); err != nil {
		return err
	}
	out, err := s.doCreateDevPod(r.Context(), u, req)
	return storageResult(w, http.StatusCreated, out, err)
}

func (s server) doCreateDevPod(ctx context.Context, u api.UserInfo, req api.CreateDevPodRequest) (api.DevPodInfo, error) {
	result, err := mutateTenantStorage(ctx, s, u.Namespace, func() (api.DevPodInfo, error) {
		return s.jobs.CreateDevPod(ctx, u.Namespace, u.Groups, req)
	})
	return result, err
}

func (s server) listDevPods(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	out, err := s.doListDevPods(r.Context(), u)
	return storageResult(w, http.StatusOK, out, err)
}

func (s server) doListDevPods(ctx context.Context, u api.UserInfo) ([]api.DevPodInfo, error) {
	result, err := s.jobs.ListDevPods(ctx, u.Namespace)
	return result, err
}

func (s server) getDevPod(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	name := r.PathValue("name")
	out, err := s.doGetDevPod(r.Context(), u, name)
	return storageResult(w, http.StatusOK, out, err)
}

func (s server) doGetDevPod(ctx context.Context, u api.UserInfo, name string) (api.DevPodInfo, error) {
	result, err := s.jobs.GetDevPod(ctx, u.Namespace, name)
	return result, err
}

func (s server) deleteDevPod(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	name := r.PathValue("name")
	err := s.doDeleteDevPod(r.Context(), u, name)
	return storageResult(w, http.StatusNoContent, nil, err)
}

func (s server) doDeleteDevPod(ctx context.Context, u api.UserInfo, name string) error {
	err := s.jobs.DeleteDevPod(ctx, u.Namespace, name)
	return err
}

func (s server) execDevPod(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	if r.Method != http.MethodGet || !websocket.IsWebSocketUpgrade(r) {
		if _, err := s.jobs.GetDevPod(r.Context(), u.Namespace, r.PathValue("name")); err != nil {
			return err
		}
		return invalid("a WebSocket upgrade is required")
	}
	pod, touch, err := s.jobs.OpenDevPod(r.Context(), u.Namespace, r.PathValue("name"), 0)
	if err != nil {
		return err
	}
	if s.interactive == nil {
		return api.Error{Code: "BAD_GATEWAY", Message: "DevPod streaming is unavailable"}
	}
	proxy.ServeTerminal(w, r, func(ctx context.Context, opts remotecommand.StreamOptions) error {
		return s.interactive.Exec(ctx, u.Namespace, pod, opts)
	}, activity(r.Context(), touch))
	return nil
}

func activity(ctx context.Context, touch func(context.Context) error) func() {
	var mu sync.Mutex
	next := time.Now().Add(10 * time.Second)
	return func() {
		mu.Lock()
		if time.Now().Before(next) || ctx.Err() != nil {
			mu.Unlock()
			return
		}
		next = time.Now().Add(10 * time.Second)
		mu.Unlock()
		timeout, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		_ = touch(timeout)
	}
}

type activityConn struct {
	net.Conn
	touch func()
}

func (c activityConn) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b)
	if n > 0 {
		c.touch()
	}
	return n, err
}

func (c activityConn) Write(b []byte) (int, error) {
	n, err := c.Conn.Write(b)
	if n > 0 {
		c.touch()
	}
	return n, err
}

func (s server) proxyDevPod(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	if r.Method == http.MethodConnect || r.Method == http.MethodTrace {
		return invalid("unsupported proxy method")
	}
	port, err := strconv.Atoi(r.PathValue("port"))
	if err != nil || port < 1024 || port > 65535 || strconv.Itoa(port) != r.PathValue("port") {
		return invalid("invalid DevPod port")
	}
	if websocket.IsWebSocketUpgrade(r) {
		if origin := r.Header.Get("Origin"); origin != "" {
			parsed, err := url.Parse(origin)
			if err != nil || !strings.EqualFold(parsed.Host, r.Host) {
				return api.Error{Code: "FORBIDDEN", Message: "cross-origin WebSocket upgrade denied"}
			}
		}
	}
	pod, touch, err := s.jobs.OpenDevPod(r.Context(), u.Namespace, r.PathValue("name"), port)
	if err != nil {
		return err
	}
	if s.interactive == nil {
		return api.Error{Code: "BAD_GATEWAY", Message: "DevPod streaming is unavailable"}
	}
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	address, err := s.interactive.Forward(ctx, u.Namespace, pod, port)
	if err != nil {
		return api.Error{Code: "BAD_GATEWAY", Message: "could not connect to the DevPod port"}
	}
	prefix := "/api/v1/devpods/" + r.PathValue("name") + "/proxy/" + strconv.Itoa(port)
	if s.appHost(r.Host) {
		prefix = ""
	}
	refresh := activity(ctx, touch)
	transport := &http.Transport{DisableKeepAlives: true, ResponseHeaderTimeout: 30 * time.Second,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			conn, err := (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, "tcp", address)
			if err != nil {
				return nil, err
			}
			return activityConn{Conn: conn, touch: refresh}, nil
		}}
	target := &url.URL{Scheme: "http", Host: address}
	// The port-forward listener is request-scoped. Give the app a stable local authority.
	appHost := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	p := httputil.ReverseProxy{
		Transport: transport,
		Rewrite: func(p *httputil.ProxyRequest) {
			p.SetURL(target)
			p.Out.Host = appHost
			p.Out.URL.Path = "/" + r.PathValue("rest")
			if raw, ok := strings.CutPrefix(p.In.URL.EscapedPath(), prefix); ok && raw != "" {
				p.Out.URL.RawPath = raw
			} else {
				p.Out.URL.RawPath = ""
			}
			proxy.StripAuthHeaders(p.Out)
			p.Out.Header.Set("X-Forwarded-Prefix", prefix)
			for _, header := range []string{"Origin", "Referer"} {
				source, err := url.Parse(p.In.Header.Get(header))
				if err != nil || source.User != nil || !strings.EqualFold(source.Host, p.In.Host) ||
					(source.Scheme != "http" && source.Scheme != "https") {
					continue
				}
				if header == "Referer" && prefix != "" && !strings.HasPrefix(source.Path, prefix+"/") {
					continue
				}
				source.Scheme, source.Host = "http", appHost
				p.Out.Header.Set(header, source.String())
			}
		},
		ModifyResponse: func(resp *http.Response) error {
			proxy.ProxyLocation(resp, prefix, appHost, address, r.Host)
			resp.Header.Del("Clear-Site-Data")
			resp.Header.Del("Service-Worker-Allowed")
			cookies := resp.Cookies()
			resp.Header.Del("Set-Cookie")
			for _, c := range cookies {
				if c.Name == auth.SessionCookie || c.Name == auth.AppCookie || c.Name == auth.LoginCookie {
					continue
				}
				c.Domain = ""
				if !strings.HasPrefix(c.Path, "/") {
					c.Path = "/"
				}
				c.Path = prefix + c.Path
				resp.Header.Add("Set-Cookie", c.String())
			}
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, _ error) {
			writeError(w, http.StatusBadGateway, "BAD_GATEWAY", "DevPod port is unavailable")
		},
	}
	p.ServeHTTP(w, r.WithContext(ctx))
	return nil
}

func (s server) submitWorkflow(w http.ResponseWriter, r *http.Request, u api.UserInfo, token string) error {
	var req api.SubmitWorkflowRequest
	if err := readRequest(w, r, int64(s.db.EffectiveSettings(r.Context(), s.cfg).Server.MaxPatchBytes)*6+(2<<20), &req); err != nil {
		return err
	}
	var gitUsername string
	if gitToken := r.Header.Get("X-Heph-Git-Token"); gitToken != "" {
		token = gitToken
		gitUsername = r.Header.Get("X-Heph-Git-Username")
	}
	out, err := s.doSubmitWorkflow(r.Context(), u, req, token, gitUsername)
	return storageResult(w, http.StatusCreated, out, err)
}

func (s server) doSubmitWorkflow(ctx context.Context, u api.UserInfo, req api.SubmitWorkflowRequest, token, gitUsername string) (api.WorkflowInfo, error) {
	if err := s.tenants.EnsureWorkflowExecutor(ctx, u.Namespace); err != nil {
		return *new(api.WorkflowInfo), err
	}
	result, err := mutateTenantStorage(ctx, s, u.Namespace, func() (api.WorkflowInfo, error) {
		return s.jobs.SubmitWorkflow(ctx, u.Namespace, u.Groups, req, token, gitUsername)
	})
	return result, err
}

func (s server) listWorkflows(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	out, err := s.doListWorkflows(r.Context(), u)
	return storageResult(w, http.StatusOK, out, err)
}

func (s server) doListWorkflows(ctx context.Context, u api.UserInfo) ([]api.WorkflowInfo, error) {
	result, err := s.jobs.ListWorkflows(ctx, u.Namespace)
	return result, err
}

func (s server) getWorkflow(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	name := r.PathValue("name")
	out, err := s.doGetWorkflow(r.Context(), u, name)
	return storageResult(w, http.StatusOK, out, err)
}

func (s server) doGetWorkflow(ctx context.Context, u api.UserInfo, name string) (api.WorkflowInfo, error) {
	result, err := s.jobs.GetWorkflow(ctx, u.Namespace, name)
	return result, err
}

func (s server) terminateWorkflow(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	name := r.PathValue("name")
	err := s.doCancelWorkflow(r.Context(), u, name)
	return storageResult(w, http.StatusNoContent, nil, err)
}

func (s server) doCancelWorkflow(ctx context.Context, u api.UserInfo, name string) error {
	if err := s.jobs.TerminateWorkflow(ctx, u.Namespace, name); err != nil {
		return err
	}
	return nil
}

func (s server) deleteWorkflow(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	name := r.PathValue("name")
	err := s.doDeleteWorkflow(r.Context(), u, name)
	return storageResult(w, http.StatusNoContent, nil, err)
}

func (s server) doDeleteWorkflow(ctx context.Context, u api.UserInfo, name string) error {
	err := s.jobs.DeleteWorkflow(ctx, u.Namespace, name)
	return err
}

func (s server) workflowLogs(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	follow, tail, err := logOptions(r)
	if err != nil {
		return err
	}
	pods, err := s.workflowLogPods(r.Context(), u, r.PathValue("name"), r.URL.Query().Get("node"))
	if err != nil {
		return err
	}
	return proxy.WriteContainer(w, r, s.logs, u.Namespace, pods, "main", follow, tail)
}

func (s server) workflowLogPods(ctx context.Context, u api.UserInfo, name, node string) ([]string, error) {
	result, err := s.jobs.GetWorkflow(ctx, u.Namespace, name)
	if err != nil {
		return nil, err
	}
	var pods []string
	for _, n := range result.Nodes {
		if n.PodName != "" && (node == "" || node == n.ID || node == n.Name || node == n.DisplayName) && !slices.Contains(pods, n.PodName) {
			pods = append(pods, n.PodName)
		}
	}
	if len(pods) == 0 {
		return nil, api.Error{Code: "NOT_FOUND", Message: "no matching workflow node pod"}
	}
	return pods, nil
}

func (s server) usage(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	out, err := s.doUsage(r.Context(), u)
	return storageResult(w, http.StatusOK, out, err)
}

func (s server) doUsage(ctx context.Context, u api.UserInfo) (api.UsageSummary, error) {
	quota, err := s.jobs.GetQuota(ctx, u.Namespace)
	if err != nil {
		return *new(api.UsageSummary), err
	}
	jobs, err := s.jobs.ListJobs(ctx, u.Namespace, 0)
	if err != nil {
		return *new(api.UsageSummary), err
	}
	devs, err := s.jobs.ListDevPods(ctx, u.Namespace)
	if err != nil {
		return *new(api.UsageSummary), err
	}
	workflows, err := s.jobs.ListWorkflows(ctx, u.Namespace)
	if err != nil {
		return *new(api.UsageSummary), err
	}
	out := api.UsageSummary{Username: u.Username, Namespace: u.Namespace,
		ClusterQueue: quota.ClusterQueue.Name, Cohort: quota.ClusterQueue.Cohort, Quota: quota, IsolationProfiles: []string{}}
	for _, job := range jobs {
		switch job.Status {
		case "Queued", "Pending", "Running":
			out.ActiveJobs++
		}
	}
	for _, dev := range devs {
		switch dev.Status {
		case "Queued", "Pending", "Running":
			out.ActiveDevPods++
		}
	}
	for _, wf := range workflows {
		switch wf.Status {
		case "Pending", "Running":
			out.ActiveWorkflows++
		}
	}
	for _, f := range s.cfg.Flavors {
		if f.IsolationProfile != "" && !slices.Contains(out.IsolationProfiles, f.IsolationProfile) {
			out.IsolationProfiles = append(out.IsolationProfiles, f.IsolationProfile)
		}
	}
	slices.Sort(out.IsolationProfiles)
	return out, nil
}
