package mcp

import (
	"context"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

func addDataTools(s *sdk.Server, c Service) {
	AddTool(s, "list_data", "List platform objects and common prefixes in the tenant namespace", func(ctx context.Context, in struct {
		dataPrefix
		Recursive bool `json:"recursive,omitempty"`
	}) (api.DataListing, error) {
		return c.ListData(ctx, in.Prefix, in.Recursive)
	})
	AddTool(s, "data_usage", "Read object count and size under a tenant prefix", func(ctx context.Context, in dataPrefix) (api.DataUsage, error) {
		out, err := c.ListData(ctx, in.Prefix, false)
		return out.DataUsage, err
	})
	AddTool(s, "delete_data", "Delete an object or a tenant prefix", func(ctx context.Context, in dataDelete) (map[string]string, error) {
		if err := c.DeleteData(ctx, in.Path, in.Recursive); err != nil {
			return nil, err
		}
		return map[string]string{"path": in.Path, "status": "deleted"}, nil
	})
	AddTool(s, "list_secrets", "List tenant secret names, key names and timestamps", func(ctx context.Context, _ empty) ([]api.SecretInfo, error) {
		return c.ListSecrets(ctx)
	})
	AddTool(s, "export_data", "Export a workspace or volume path to S3 asynchronously", c.ExportData)
	AddTool(s, "list_storage_sources", "List tenant storage sources", func(ctx context.Context, _ empty) ([]api.StorageSource, error) {
		return c.ListStorageSources(ctx)
	})
	AddTool(s, "retry_export", "Retry a failed export", func(ctx context.Context, in struct {
		ID string `json:"id"`
	}) (api.DataExport, error) {
		return c.RetryExport(ctx, in.ID)
	})
	AddTool(s, "list_exports", "List durable export attempts and status", func(ctx context.Context, _ empty) ([]api.DataExport, error) {
		return c.ListExports(ctx)
	})
}

type dataPrefix struct {
	Prefix string `json:"prefix,omitempty"`
}

type dataDelete struct {
	Path      string `json:"path"`
	Recursive bool   `json:"recursive,omitempty"`
}
