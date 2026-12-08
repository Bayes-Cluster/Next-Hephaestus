package client

import (
	"context"
	"net/http"
	"net/url"
	"strconv"

	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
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
	path, err := resourcePath("/secrets", name)
	if err != nil {
		return out, err
	}
	err = c.json(ctx, http.MethodPut, path, values, &out)
	return
}

func (c *Client) DeleteSecret(ctx context.Context, name string) error {
	path, err := resourcePath("/secrets", name)
	if err != nil {
		return err
	}
	return c.json(ctx, http.MethodDelete, path, nil, nil)
}

func (c *Client) ListGitCredentials(ctx context.Context) (out []api.GitCredentialBinding, err error) {
	err = c.json(ctx, http.MethodGet, "/git-credentials", nil, &out)
	return
}

// BindGitCredential binds one Git host to a vault secret. The server validates the host and the
// secret's keys; the plaintext never passes through the client.
func (c *Client) BindGitCredential(ctx context.Context, req api.GitCredentialBinding) (out api.GitCredentialBinding, err error) {
	err = c.json(ctx, http.MethodPost, "/git-credentials", req, &out)
	return
}

func (c *Client) UnbindGitCredential(ctx context.Context, host string) error {
	path, err := resourcePath("/git-credentials", host)
	if err != nil {
		return err
	}
	return c.json(ctx, http.MethodDelete, path, nil, nil)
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
	path, err := resourcePath("/storage-sources", name)
	if err != nil {
		return err
	}
	return c.json(ctx, http.MethodDelete, path, nil, nil)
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
	path, err := resourcePath("/exports", id)
	if err != nil {
		return out, err
	}
	err = c.json(ctx, http.MethodPost, path+"/retry", nil, &out)
	return
}

// CancelExport cancels a queued or running export. A finished export answers 409.
func (c *Client) CancelExport(ctx context.Context, id string) error {
	path, err := resourcePath("/exports", id)
	if err != nil {
		return err
	}
	return c.json(ctx, http.MethodPost, path+"/cancel", nil, nil)
}

func (c *Client) GetExport(ctx context.Context, id string) (out api.DataExport, err error) {
	path, err := resourcePath("/exports", id)
	if err != nil {
		return out, err
	}
	err = c.json(ctx, http.MethodGet, path, nil, &out)
	return
}
