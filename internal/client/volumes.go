package client

import (
	"context"
	"net/http"

	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
)

func (c *Client) ListVolumes(ctx context.Context) (out []api.VolumeInfo, err error) {
	err = c.json(ctx, http.MethodGet, "/volumes", nil, &out)
	return
}

func (c *Client) CreateVolume(ctx context.Context, req api.CreateVolumeRequest) (out api.VolumeInfo, err error) {
	err = c.json(ctx, http.MethodPost, "/volumes", req, &out)
	return
}

func (c *Client) ResizeVolume(ctx context.Context, name string, req api.ResizeVolumeRequest) (out api.VolumeInfo, err error) {
	path, err := resourcePath("/volumes", name)
	if err == nil {
		err = c.json(ctx, http.MethodPatch, path, req, &out)
	}
	return
}

func (c *Client) DeleteVolume(ctx context.Context, name string) error {
	path, err := resourcePath("/volumes", name)
	if err != nil {
		return err
	}
	return c.json(ctx, http.MethodDelete, path, nil, nil)
}
