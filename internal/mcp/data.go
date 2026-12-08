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
		listing, err := c.ListData(ctx, in.Prefix, in.Recursive)
		if listing.Objects == nil {
			listing.Objects = []api.DataObject{}
		}
		if listing.Prefixes == nil {
			listing.Prefixes = []string{}
		}
		return listing, err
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
	AddTool(s, "list_secrets", "List tenant secret names, key names and timestamps", func(ctx context.Context, _ empty) (items[api.SecretInfo], error) {
		secrets, err := c.ListSecrets(ctx)
		return listOf(secrets), err
	})
	AddTool(s, "list_git_credentials", "List the Git hosts bound to tenant vault secrets for private-repo clones", func(ctx context.Context, _ empty) (items[api.GitCredentialBinding], error) {
		bindings, err := c.ListGitCredentials(ctx)
		return listOf(bindings), err
	})
	AddTool(s, "get_export", "Read one export attempt by ID with its status and destination", func(ctx context.Context, in struct {
		ID string `json:"id"`
	}) (api.DataExport, error) {
		return c.GetExport(ctx, in.ID)
	})
	AddTool(s, "export_data", "Export a workspace or volume path to S3 asynchronously", c.ExportData)
	AddTool(s, "list_storage_sources", "List tenant storage sources", func(ctx context.Context, _ empty) (items[api.StorageSource], error) {
		sources, err := c.ListStorageSources(ctx)
		return listOf(sources), err
	})
	AddTool(s, "retry_export", "Retry a failed export", func(ctx context.Context, in struct {
		ID string `json:"id"`
	}) (api.DataExport, error) {
		return c.RetryExport(ctx, in.ID)
	})
	AddTool(s, "cancel_export", "Cancel a queued or running export; a finished export refuses", func(ctx context.Context, in struct {
		ID string `json:"id"`
	}) (map[string]string, error) {
		if err := c.CancelExport(ctx, in.ID); err != nil {
			return nil, err
		}
		return map[string]string{"id": in.ID, "status": "canceled"}, nil
	})
	AddTool(s, "list_exports", "List durable export attempts and status", func(ctx context.Context, _ empty) (items[api.DataExport], error) {
		exports, err := c.ListExports(ctx)
		return listOf(exports), err
	})
}

type dataPrefix struct {
	Prefix string `json:"prefix,omitempty" jsonschema:"Tenant key prefix to list under, empty for the namespace root"`
}

type dataDelete struct {
	Path      string `json:"path" jsonschema:"Object key or tenant prefix; recursive removes everything under it"`
	Recursive bool   `json:"recursive,omitempty" jsonschema:"Delete every object under path"`
}
