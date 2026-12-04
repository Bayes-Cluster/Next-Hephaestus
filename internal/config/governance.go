package config

import (
	"context"
	"slices"

	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
)

type governanceKey struct{}

func WithGovernance(ctx context.Context, t api.AdminTenantInfo) context.Context {
	return context.WithValue(ctx, governanceKey{}, t)
}

func Governance(ctx context.Context) api.AdminTenantInfo {
	t, _ := ctx.Value(governanceKey{}).(api.AdminTenantInfo)
	return t
}

type groupKey struct{}

// WithGroup records the group a request acts under: the queue its workloads use, its dataset
// allowlist and its billing state.
func WithGroup(ctx context.Context, g api.Group) context.Context {
	return context.WithValue(ctx, groupKey{}, g)
}

func Group(ctx context.Context) api.Group {
	g, _ := ctx.Value(groupKey{}).(api.Group)
	return g
}

// GroupDatasets returns the configured datasets a group may mount: its own allowlist, or the
// datasets configured for the group when it has none.
func (c *Config) GroupDatasets(g api.Group) []Dataset {
	if !g.DatasetsOverridden {
		return c.authorizedDatasets(g.ID)
	}
	out := []Dataset{}
	for _, d := range c.Datasets {
		if slices.Contains(g.AllowedDatasets, d.Name) {
			out = append(out, d)
		}
	}
	return out
}
