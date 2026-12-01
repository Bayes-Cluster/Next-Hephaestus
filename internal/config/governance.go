package config

import (
	"context"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	"slices"
)

type governanceKey struct{}

func WithGovernance(ctx context.Context, t api.AdminTenantInfo) context.Context {
	return context.WithValue(ctx, governanceKey{}, t)
}

func Governance(ctx context.Context) api.AdminTenantInfo {
	t, _ := ctx.Value(governanceKey{}).(api.AdminTenantInfo)
	return t
}

func (c *Config) TenantDatasets(ctx context.Context, groups []string) []Dataset {
	t := Governance(ctx)
	if !t.DatasetsOverridden {
		return c.AuthorizedDatasets(groups)
	}
	out := []Dataset{}
	for _, d := range c.Datasets {
		if slices.Contains(t.AllowedDatasets, d.Name) {
			out = append(out, d)
		}
	}
	return out
}
