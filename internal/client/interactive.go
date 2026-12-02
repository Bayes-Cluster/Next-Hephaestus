package client

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	"github.com/gorilla/websocket"
)

func (c *Client) OpenTerminal(ctx context.Context, name string) (*websocket.Conn, error) {
	return c.openTerminal(ctx, name, nil)
}

func (c *Client) OpenExec(ctx context.Context, name string, req api.DevPodExecRequest, stdin, tty bool) (*websocket.Conn, error) {
	conn, err := c.openTerminal(ctx, name, url.Values{"stream": {"exec"}})
	if err != nil {
		return nil, err
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	_ = conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
	err = conn.WriteJSON(api.TerminalStart{Type: "start", Command: req.Command, Workdir: req.Workdir, Stdin: stdin, TTY: tty})
	if ctx.Err() != nil {
		err = ctx.Err()
	}
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	return conn, nil
}

func (c *Client) openTerminal(ctx context.Context, name string, query url.Values) (*websocket.Conn, error) {
	path, err := resourcePath(devPodsPath, name)
	if err != nil {
		return nil, err
	}
	u, err := url.Parse(c.base + "/api/v1" + path + "/exec")
	if err != nil {
		return nil, err
	}
	switch u.Scheme {
	case "http":
		u.Scheme = "ws"
	case "https":
		u.Scheme = "wss"
	}
	u.RawQuery = query.Encode()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	for {
		h := make(http.Header)
		if c.tokens != nil {
			bearer, _, err := c.tokens(ctx)
			if err != nil {
				return nil, err
			}
			h.Set("Authorization", "Bearer "+bearer)
		}
		conn, response, err := websocket.DefaultDialer.DialContext(ctx, u.String(), h)
		if err == nil {
			return conn, nil
		}
		if response == nil {
			return nil, err
		}
		err = responseError(response)
		var detail api.Error
		if response.StatusCode != http.StatusConflict || !errors.As(err, &detail) || detail.Code != "NOT_READY" {
			return nil, fmt.Errorf("opening DevPod terminal: %w", err)
		}
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("waiting for DevPod: %w", ctx.Err())
		case <-time.After(2 * time.Second):
		}
	}
}

func (c *Client) PortForward(ctx context.Context, name string, local, remote int, out io.Writer) error {
	path, err := resourcePath(devPodsPath, name)
	if err != nil {
		return err
	}
	info, err := c.GetDevPod(ctx, name)
	if err != nil {
		return err
	}
	available := false
	for _, port := range info.Ports {
		available = available || port == remote
	}
	if !available {
		return fmt.Errorf("port %d was not declared on this DevPod", remote)
	}
	target, err := url.Parse(c.base + "/api/v1" + path + "/proxy/" + strconv.Itoa(remote))
	if err != nil {
		return err
	}
	listener, err := net.Listen("tcp4", net.JoinHostPort("127.0.0.1", strconv.Itoa(local)))
	if err != nil {
		return err
	}
	defer listener.Close()
	localAddress := listener.Addr().String()
	localOrigin := "http://" + localAddress
	p := &httputil.ReverseProxy{
		Rewrite: func(p *httputil.ProxyRequest) {
			p.SetURL(target)
			p.Out.Header.Del("Authorization")
			p.Out.Header.Del("X-Heph-Git-Token")
			p.Out.Header.Del("X-Heph-Git-Username")
			if p.In.Header.Get("Origin") == localOrigin {
				p.Out.Header.Set("Origin", target.Scheme+"://"+target.Host)
			}
			referer, err := url.Parse(p.In.Referer())
			if err == nil && referer.Scheme == "http" && referer.Host == localAddress && referer.User == nil {
				escaped := target.EscapedPath() + referer.EscapedPath()
				referer.Scheme, referer.Host = target.Scheme, target.Host
				referer.Path = target.Path + referer.Path
				referer.RawPath = escaped
				p.Out.Header.Set("Referer", referer.String())
			}
		},
		ModifyResponse: func(resp *http.Response) error {
			if redirect := resp.Header.Get("Location"); strings.HasPrefix(redirect, target.Path+"/") {
				resp.Header.Set("Location", strings.TrimPrefix(redirect, target.Path))
			}
			cookies := resp.Cookies()
			resp.Header.Del("Set-Cookie")
			for _, cookie := range cookies {
				if path, ok := strings.CutPrefix(cookie.Path, target.Path); ok {
					cookie.Path = path
					resp.Header.Add("Set-Cookie", cookie.String())
				}
			}
			return nil
		},
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	defer transport.CloseIdleConnections()
	transport.ResponseHeaderTimeout = 45 * time.Second
	p.Transport = bearerTransport{transport: transport, tokens: c.tokens}
	server := &http.Server{
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       time.Minute,
		BaseContext:       func(net.Listener) context.Context { return ctx },
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			origin := r.Header.Get("Origin")
			if r.Host != localAddress || (origin != "" && origin != localOrigin) || r.Header.Get("Sec-Fetch-Site") == "cross-site" {
				http.Error(w, "cross-origin request denied", http.StatusForbidden)
				return
			}
			for _, segment := range strings.Split(r.URL.EscapedPath(), "/") {
				value, err := url.PathUnescape(segment)
				if err != nil || value == "." || value == ".." || strings.ContainsAny(value, "/\\%") {
					http.Error(w, "invalid proxy path", http.StatusBadRequest)
					return
				}
			}
			p.ServeHTTP(w, r)
		}),
	}
	stop := context.AfterFunc(ctx, func() { _ = server.Close() })
	defer stop()
	fmt.Fprintln(out, localOrigin+"/")
	err = server.Serve(listener)
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

type bearerTransport struct {
	transport http.RoundTripper
	tokens    Tokens
}

func (b bearerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if b.tokens != nil {
		bearer, _, err := b.tokens(r.Context())
		if err != nil {
			return nil, err
		}
		r = r.Clone(r.Context())
		r.Header.Set("Authorization", "Bearer "+bearer)
	}
	return b.transport.RoundTrip(r)
}
