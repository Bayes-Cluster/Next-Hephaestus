package client

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestClientHealthz(t *testing.T) {
	ok := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/healthz" {
			t.Errorf("healthz probe hit %s", r.URL)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	}))
	defer ok.Close()
	c, err := NewClient(ok.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Healthz(context.Background()); err != nil {
		t.Fatalf("Healthz = %v", err)
	}

	failing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "down", http.StatusServiceUnavailable)
	}))
	defer failing.Close()
	c, err = NewClient(failing.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	err = c.Healthz(context.Background())
	var status *StatusError
	if err == nil || !errors.As(err, &status) || status.Status != http.StatusServiceUnavailable {
		t.Fatalf("Healthz on a 503 = %v", err)
	}
}
