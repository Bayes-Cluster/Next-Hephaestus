package client

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestPortForwardAdaptsBrowserHeadersAndRedirects(t *testing.T) {
	const prefix = "/api/v1/devpods/studio/proxy/8888"
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer token" {
			t.Error("control plane request missing bearer token")
		}
		if r.URL.Path == "/api/v1/devpods/studio" {
			io.WriteString(w, `{"ports":[8888]}`)
			return
		}
		if got := r.URL.Path; got != prefix+"/api/sessions" {
			t.Errorf("upstream path = %q", got)
		}
		if got := r.Header.Get("Origin"); got != "http://"+r.Host {
			t.Errorf("upstream Origin = %q", got)
		}
		if got := r.Referer(); got != "http://"+r.Host+prefix+"/lab" {
			t.Errorf("upstream Referer = %q", got)
		}
		w.Header().Set("Location", prefix+"/lab")
		w.WriteHeader(http.StatusFound)
	}))
	defer upstream.Close()
	client, err := NewClient(upstream.URL, func(context.Context) (string, string, error) { return "token", "", nil })
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	address := make(chan string, 1)
	done := make(chan error, 1)
	go func() { done <- client.PortForward(ctx, "studio", 0, 8888, addressWriter{address}) }()
	var base string
	select {
	case base = <-address:
	case err := <-done:
		t.Fatalf("port forward stopped: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"api/sessions", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Origin", strings.TrimSuffix(base, "/"))
	req.Header.Set("Referer", base+"lab")
	browser := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := browser.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if got := resp.Header.Get("Location"); resp.StatusCode != http.StatusFound || got != "/lab" {
		t.Errorf("loopback response = %d, Location %q", resp.StatusCode, got)
	}
}

type addressWriter struct{ address chan<- string }

func (w addressWriter) Write(p []byte) (int, error) {
	w.address <- strings.TrimSpace(string(p))
	return len(p), nil
}
