package server

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
)

func TestBrowseBudget(t *testing.T) {
	s := server{browseSlots: make(chan struct{}, 4)}
	for range 4 {
		s.browseSlots <- struct{}{}
		defer func() { <-s.browseSlots }()
	}
	called := false
	h := s.withBrowseBudget(func(_ http.ResponseWriter, r *http.Request, _ api.UserInfo, _ string) error {
		called = true
		<-r.Context().Done()
		return r.Context().Err()
	})
	r := httptest.NewRequest("GET", "/", nil)
	var detail api.Error
	if err := h(nil, r, api.UserInfo{}, ""); !errors.As(err, &detail) || detail.Code != "UNAVAILABLE" || called {
		t.Fatalf("saturated budget entered handler: %v, called=%v", err, called)
	}
	<-s.browseSlots
	defer func() { s.browseSlots <- struct{}{} }()
	ctx, cancel := context.WithTimeout(r.Context(), time.Millisecond)
	defer cancel()
	if err := h(nil, r.WithContext(ctx), api.UserInfo{}, ""); !errors.As(err, &detail) || detail.Code != "UNAVAILABLE" || !called {
		t.Fatalf("deadline was not propagated: %v, called=%v", err, called)
	}
}

// TestBrowseBudgetDownload keeps downloads inside the browse concurrency pool but outside the
// 20 s budget: a download streams for as long as the client stays, and the helper Job's own
// deadline bounds a stalled one.
func TestBrowseBudgetDownload(t *testing.T) {
	s := server{browseSlots: make(chan struct{}, 4)}
	for range 4 {
		s.browseSlots <- struct{}{}
		defer func() { <-s.browseSlots }()
	}
	var detail api.Error
	deadline := true
	h := s.withBrowseBudget(func(_ http.ResponseWriter, r *http.Request, _ api.UserInfo, _ string) error {
		_, deadline = r.Context().Deadline()
		return nil
	})
	r := httptest.NewRequest("GET", "/?path=out.bin&download=true", nil)
	if err := h(nil, r, api.UserInfo{}, ""); !errors.As(err, &detail) || detail.Code != "UNAVAILABLE" {
		t.Fatalf("saturated budget refused a download: %v", err)
	}
	<-s.browseSlots
	defer func() { s.browseSlots <- struct{}{} }()
	if err := h(nil, r, api.UserInfo{}, ""); err != nil || deadline {
		t.Fatalf("download carried a deadline: %v, deadline=%v", err, deadline)
	}
}
