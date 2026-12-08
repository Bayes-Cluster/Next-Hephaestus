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
		{"GetArtifact", func() error { _, err := s.GetArtifact(ctx, "catalog"); return err }},
		{"RetryArchiveRecovery", func() error { _, err := s.RetryArchiveRecovery(ctx, "catalog", 1, ""); return err }},
		{"GetExport", func() error { _, err := s.GetExport(ctx, "export"); return err }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var apiErr api.Error
			if err := tc.call(); !errors.As(err, &apiErr) || apiErr.Code != "UNAVAILABLE" {
				t.Fatalf("error = %v, want UNAVAILABLE", err)
			}
		})
	}
}

// The named reads answer the one invalid-resource-name refusal before anything else — true
// of GetArtifact and GetExport, whose preparation needs no store. The group-scoped paths
// (prepareGroup, prepareArtifact) answer UNAVAILABLE or NOT_FOUND from that preparation
// before the name check runs, so their refusals are covered by TestMCPReadWithoutStore.
func TestMCPNamedRefusals(t *testing.T) {
	s := remoteService{server{cfg: &config.Config{}}}
	ctx := context.WithValue(t.Context(), remoteCallerKey{}, remoteCaller{})
	for _, tc := range []struct {
		name string
		call func(string) error
	}{
		{"GetArtifact", func(id string) error { _, err := s.GetArtifact(ctx, id); return err }},
		{"GetExport", func(id string) error { _, err := s.GetExport(ctx, id); return err }},
	} {
		for _, id := range []string{"", ".", "..", "a/b", `a\b`} {
			t.Run(tc.name+"/"+id, func(t *testing.T) {
				var apiErr api.Error
				if err := tc.call(id); !errors.As(err, &apiErr) || apiErr.Code != "INVALID_ARGUMENT" {
					t.Fatalf("%s(%q) = %v, want INVALID_ARGUMENT", tc.name, id, err)
				}
			})
		}
	}
}
