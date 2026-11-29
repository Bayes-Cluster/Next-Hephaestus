package mcp

import (
	"context"
	"net/http"

	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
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

func addVolumeTools(s *sdk.Server, c *Client) {
	addTool(s, "list_volumes", "List tenant volumes and the workloads using them", func(ctx context.Context, _ empty) ([]api.VolumeInfo, error) {
		return c.ListVolumes(ctx)
	})
	addTool(s, "create_volume", "Create a persistent volume in the tenant namespace", c.CreateVolume)
	type resizeInput struct {
		Name string `json:"name"`
		api.ResizeVolumeRequest
	}
	addTool(s, "resize_volume", "Expand a tenant volume", func(ctx context.Context, in resizeInput) (api.VolumeInfo, error) {
		return c.ResizeVolume(ctx, in.Name, in.ResizeVolumeRequest)
	})
	addTool(s, "delete_volume", "Delete an unused tenant volume", deleteTool(c.DeleteVolume))
}
