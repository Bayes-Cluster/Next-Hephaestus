package server

import (
	"context"
	"errors"
	"testing"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
)

func TestMCPReadWithoutStore(t *testing.T) {
	s := remoteService{server{cfg: &config.Config{}}}
	ctx := context.WithValue(t.Context(), remoteCallerKey{}, remoteCaller{})
	for _, tc := range []struct {
		name string
		call func() error
	}{
		{"BillingSummary", func() error { _, err := s.BillingSummary(ctx, ""); return err }},
		{"Events", func() error { _, err := s.Events(ctx, 0, 0); return err }},
		{"Groups", func() error { _, err := s.Groups(ctx); return err }},
		{"SetDefaultGroup", func() error { return s.SetDefaultGroup(ctx, "lab") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var apiErr api.Error
			if err := tc.call(); !errors.As(err, &apiErr) || apiErr.Code != "UNAVAILABLE" {
				t.Fatalf("error = %v, want UNAVAILABLE", err)
			}
		})
	}
}
