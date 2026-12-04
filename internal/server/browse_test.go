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
	for range 4 {
		browseSlots <- struct{}{}
		defer func() { <-browseSlots }()
	}
	called := false
	h := withBrowseBudget(func(_ http.ResponseWriter, r *http.Request, _ api.UserInfo, _ string) error {
		called = true
		<-r.Context().Done()
		return r.Context().Err()
	})
	r := httptest.NewRequest("GET", "/", nil)
	var detail api.Error
	if err := h(nil, r, api.UserInfo{}, ""); !errors.As(err, &detail) || detail.Code != "UNAVAILABLE" || called {
		t.Fatalf("saturated budget entered handler: %v, called=%v", err, called)
	}
	<-browseSlots
	defer func() { browseSlots <- struct{}{} }()
	ctx, cancel := context.WithTimeout(r.Context(), time.Millisecond)
	defer cancel()
	if err := h(nil, r.WithContext(ctx), api.UserInfo{}, ""); !errors.As(err, &detail) || detail.Code != "UNAVAILABLE" || !called {
		t.Fatalf("deadline was not propagated: %v, called=%v", err, called)
	}
}
