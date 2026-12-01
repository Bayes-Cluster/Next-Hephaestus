package mcp

import (
	"context"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	"net/http"
)

const devPodsPath = "/devpods"

func (c *Client) CreateDevPod(ctx context.Context, req api.CreateDevPodRequest) (out api.DevPodInfo, err error) {
	err = c.json(ctx, http.MethodPost, devPodsPath, req, &out)
	return
}

func (c *Client) ListDevPods(ctx context.Context) (out []api.DevPodInfo, err error) {
	err = c.json(ctx, http.MethodGet, devPodsPath, nil, &out)
	return
}

func (c *Client) GetDevPod(ctx context.Context, name string) (out api.DevPodInfo, err error) {
	path, err := resourcePath(devPodsPath, name)
	if err == nil {
		err = c.json(ctx, http.MethodGet, path, nil, &out)
	}
	return
}

func (c *Client) DeleteDevPod(ctx context.Context, name string) error {
	path, err := resourcePath(devPodsPath, name)
	if err != nil {
		return err
	}
	return c.json(ctx, http.MethodDelete, path, nil, nil)
}
