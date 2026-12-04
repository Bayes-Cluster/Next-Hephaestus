package client

import (
	"context"
	"net/http"

	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
)

func (c *Client) CreateAPIToken(ctx context.Context, req api.CreateAPITokenRequest) (out api.CreatedAPIToken, err error) {
	err = c.json(ctx, http.MethodPost, "/tokens", req, &out)
	return
}

func (c *Client) APITokens(ctx context.Context) (out []api.APIToken, err error) {
	err = c.json(ctx, http.MethodGet, "/tokens", nil, &out)
	return
}

func (c *Client) RevokeAPIToken(ctx context.Context, id string) error {
	path, err := resourcePath("/tokens", id)
	if err != nil {
		return err
	}
	return c.json(ctx, http.MethodDelete, path, nil, nil)
}
