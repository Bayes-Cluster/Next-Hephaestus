package server

import (
	"context"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/auth"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/proxy"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	"github.com/gorilla/websocket"
	"k8s.io/client-go/tools/remotecommand"
	"mime"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

func (s server) createDevPod(w http.ResponseWriter, r *http.Request, u api.UserInfo, token string) error {
	var req api.CreateDevPodRequest
	if err := readRequest(w, r, 65536, &req); err != nil {
		return err
	}
	var gitUsername string
	if gitToken := r.Header.Get("X-Heph-Git-Token"); gitToken != "" {
		token = gitToken
		gitUsername = r.Header.Get("X-Heph-Git-Username")
	}
	out, err := s.doCreateDevPod(r.Context(), u, req, token, gitUsername)
	return storageResult(w, http.StatusCreated, out, err)
}

func (s server) doCreateDevPod(ctx context.Context, u api.UserInfo, req api.CreateDevPodRequest, token, gitUsername string) (api.DevPodInfo, error) {
	return submitGroup(ctx, s, u, req.Group, func(ctx context.Context) (api.DevPodInfo, error) {
		return mutateTenantStorage(ctx, s, u.Namespace, func() (api.DevPodInfo, error) {
			return s.jobs.DevPods.CreateDevPod(ctx, u.Namespace, req, token, gitUsername)
		})
	})
}

func (s server) listDevPods(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	out, err := s.doListDevPods(r.Context(), u)
	return storageResult(w, http.StatusOK, out, err)
}

func (s server) doListDevPods(ctx context.Context, u api.UserInfo) ([]api.DevPodInfo, error) {
	result, err := s.jobs.DevPods.ListDevPods(ctx, u.Namespace)
	return result, err
}

func (s server) devPodLogs(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	follow, tail, err := logOptions(r)
	if err != nil {
		return err
	}
	pods, err := s.jobs.DevPods.DevPodLogPods(r.Context(), u.Namespace, r.PathValue("name"))
	if err != nil {
		return err
	}
	return s.writeLogs(w, r, u.Namespace, pods, proxy.DevContainer, follow, tail)
}

func (s server) getDevPod(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	name := r.PathValue("name")
	out, err := s.doGetDevPod(r.Context(), u, name)
	return storageResult(w, http.StatusOK, out, err)
}

func (s server) doGetDevPod(ctx context.Context, u api.UserInfo, name string) (api.DevPodInfo, error) {
	result, err := s.jobs.DevPods.GetDevPod(ctx, u.Namespace, name)
	return result, err
}

func (s server) deleteDevPod(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	name := r.PathValue("name")
	err := s.doDeleteDevPod(r.Context(), u, name, r.URL.Query().Get("uid"))
	return storageResult(w, http.StatusNoContent, nil, err)
}

func (s server) doDeleteDevPod(ctx context.Context, u api.UserInfo, name, expectedUID string) error {
	err := s.jobs.DevPods.DeleteDevPod(ctx, u.Namespace, name, expectedUID)
	return err
}

func (s server) execDevPod(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	if r.Method != http.MethodGet || !websocket.IsWebSocketUpgrade(r) {
		if _, err := s.jobs.DevPods.GetDevPod(r.Context(), u.Namespace, r.PathValue("name")); err != nil {
			return err
		}
		return invalid("a WebSocket upgrade is required")
	}
	r, release := s.streamRequest(r)
	defer release()
	pod, touch, err := s.jobs.DevPods.OpenDevPod(r.Context(), u.Namespace, r.PathValue("name"), 0)
	if err != nil {
		return err
	}
	if s.interactive == nil {
		return api.Error{Code: "BAD_GATEWAY", Message: "DevPod streaming is unavailable"}
	}
	if r.URL.Query().Get("stream") == "exec" {
		backend, ok := s.interactive.(proxy.NonInteractive)
		if !ok {
			return api.Error{Code: "BAD_GATEWAY", Message: "DevPod command execution is unavailable"}
		}
		proxy.ServeExec(w, r, func(ctx context.Context, start api.TerminalStart, opts remotecommand.StreamOptions) error {
			argv, err := devPodCommand(api.DevPodExecRequest{Command: start.Command, Workdir: start.Workdir})
			if err != nil {
				return err
			}
			return backend.Run(ctx, u.Namespace, pod, argv, opts)
		}, activity(r.Context(), touch))
		return nil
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
	pod, touch, err := s.jobs.DevPods.OpenDevPod(r.Context(), u.Namespace, r.PathValue("name"), port)
	if err != nil {
		return err
	}
	if s.interactive == nil {
		return api.Error{Code: "BAD_GATEWAY", Message: "DevPod streaming is unavailable"}
	}
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	stopStream := func() {}
	defer func() { stopStream() }()
	var address string
	var transport http.RoundTripper
	if s.forwards != nil {
		// A pooled tunnel shared across requests; it hangs off its own context, so the
		// request only registers as activity.
		addr, shared, release, err := s.forwards.acquire(ctx, u.Namespace, pod, port, touch)
		if err != nil {
			return api.Error{Code: "BAD_GATEWAY", Message: "could not connect to the DevPod port"}
		}
		defer release()
		address, transport = addr, shared
	} else {
		addr, err := s.interactive.Forward(ctx, u.Namespace, pod, port)
		if err != nil {
			return api.Error{Code: "BAD_GATEWAY", Message: "could not connect to the DevPod port"}
		}
		address = addr
		refresh := activity(ctx, touch)
		transport = &http.Transport{DisableKeepAlives: true, ResponseHeaderTimeout: 30 * time.Second,
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				conn, err := (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, "tcp", address)
				if err != nil {
					return nil, err
				}
				return activityConn{Conn: conn, touch: refresh}, nil
			}}
	}
	prefix := "/api/v1/devpods/" + r.PathValue("name") + "/proxy/" + strconv.Itoa(port)
	if s.appHost(r.Host) {
		prefix = ""
	}
	target := &url.URL{Scheme: "http", Host: address}
	// The tunnel may be pooled across requests. Give the app a stable local authority.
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
			// The proxied bytes pass through unchanged: compressing them would buffer a streaming
			// app behind the compressor and corrupt its ranged responses. An app that shipped its
			// own encoding keeps it.
			if resp.Header.Get("Content-Encoding") == "" {
				resp.Header.Set("Content-Encoding", "identity")
			}
			mediaType, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
			if s.streamShutdown != nil && (resp.StatusCode == http.StatusSwitchingProtocols || mediaType == "text/event-stream") {
				stop := context.AfterFunc(s.streamShutdown, cancel)
				stopStream = func() { stop() }
				if s.streamShutdown.Err() != nil {
					cancel()
				}
			}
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
