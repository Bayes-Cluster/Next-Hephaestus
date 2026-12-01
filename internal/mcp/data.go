package mcp

import (
	"context"
	"net/http"
	"net/url"
	"strconv"

	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

func (c *Client) ListData(ctx context.Context, prefix string, recursive bool) (out api.DataListing, err error) {
	q := url.Values{"prefix": {prefix}, "recursive": {strconv.FormatBool(recursive)}}
	err = c.json(ctx, http.MethodGet, "/data?"+q.Encode(), nil, &out)
	return
}

func (c *Client) DeleteData(ctx context.Context, path string, recursive bool) error {
	q := url.Values{"path": {path}, "recursive": {strconv.FormatBool(recursive)}}
	return c.json(ctx, http.MethodDelete, "/data?"+q.Encode(), nil, nil)
}

func (c *Client) PresignData(ctx context.Context, path string, upload bool) (out api.PresignedTransfer, err error) {
	operation := "download"
	if upload {
		operation = "upload"
	}
	err = c.json(ctx, http.MethodPost, "/data/presign-"+operation, api.DataPath{Path: path}, &out)
	return
}

func (c *Client) ListSecrets(ctx context.Context) (out []api.SecretInfo, err error) {
	err = c.json(ctx, http.MethodGet, "/secrets", nil, &out)
	return
}

func (c *Client) SetSecret(ctx context.Context, name string, values map[string]string) (out api.SecretInfo, err error) {
	err = c.json(ctx, http.MethodPut, "/secrets/"+url.PathEscape(name), values, &out)
	return
}

func (c *Client) DeleteSecret(ctx context.Context, name string) error {
	return c.json(ctx, http.MethodDelete, "/secrets/"+url.PathEscape(name), nil, nil)
}

func (c *Client) ListStorageSources(ctx context.Context) (out []api.StorageSource, err error) {
	err = c.json(ctx, http.MethodGet, "/storage-sources", nil, &out)
	return
}

func (c *Client) AddStorageSource(ctx context.Context, req api.StorageSource) (out api.StorageSource, err error) {
	err = c.json(ctx, http.MethodPost, "/storage-sources", req, &out)
	return
}

func (c *Client) DeleteStorageSource(ctx context.Context, name string) error {
	return c.json(ctx, http.MethodDelete, "/storage-sources/"+url.PathEscape(name), nil, nil)
}

func (c *Client) ExportData(ctx context.Context, req api.ExportRequest) (out api.DataExport, err error) {
	err = c.json(ctx, http.MethodPost, "/exports", req, &out)
	return
}

func (c *Client) ListExports(ctx context.Context) (out []api.DataExport, err error) {
	err = c.json(ctx, http.MethodGet, "/exports", nil, &out)
	return
}

func (c *Client) RetryExport(ctx context.Context, id string) (out api.DataExport, err error) {
	err = c.json(ctx, http.MethodPost, "/exports/"+url.PathEscape(id)+"/retry", nil, &out)
	return
}

type dataPrefix struct {
	Prefix string `json:"prefix,omitempty"`
}

type dataDelete struct {
	Path      string `json:"path"`
	Recursive bool   `json:"recursive,omitempty"`
}

func addDataTools(s *sdk.Server, c *Client) {
	addTool(s, "list_data", "List platform objects and common prefixes in the tenant namespace", func(ctx context.Context, in dataPrefix) (api.DataListing, error) {
		return c.ListData(ctx, in.Prefix, false)
	})
	addTool(s, "data_usage", "Read object count and size under a tenant prefix", func(ctx context.Context, in dataPrefix) (api.DataUsage, error) {
		out, err := c.ListData(ctx, in.Prefix, false)
		return out.DataUsage, err
	})
	addTool(s, "delete_data", "Delete an object or a tenant prefix", func(ctx context.Context, in dataDelete) (map[string]string, error) {
		if err := c.DeleteData(ctx, in.Path, in.Recursive); err != nil {
			return nil, err
		}
		return map[string]string{"path": in.Path, "status": "deleted"}, nil
	})
	addTool(s, "list_secrets", "List tenant secret names, key names and timestamps", func(ctx context.Context, _ empty) ([]api.SecretInfo, error) {
		return c.ListSecrets(ctx)
	})
	addTool(s, "export_data", "Export a workspace or volume path to S3 asynchronously", c.ExportData)
	addTool(s, "list_storage_sources", "List tenant storage sources", func(ctx context.Context, _ empty) ([]api.StorageSource, error) {
		return c.ListStorageSources(ctx)
	})
	addTool(s, "retry_export", "Retry a failed export", func(ctx context.Context, in struct {
		ID string `json:"id"`
	}) (api.DataExport, error) {
		return c.RetryExport(ctx, in.ID)
	})
	addTool(s, "list_exports", "List durable export attempts and status", func(ctx context.Context, _ empty) ([]api.DataExport, error) {
		return c.ListExports(ctx)
	})
}
