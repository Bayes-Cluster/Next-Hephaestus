package mcp

import (
	"context"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

func addVolumeTools(s *sdk.Server, c Service) {
	AddTool(s, "list_volumes", "List tenant volumes and the workloads using them", func(ctx context.Context, _ empty) (items[api.VolumeInfo], error) {
		volumes, err := c.ListVolumes(ctx)
		return listOf(volumes), err
	})
	AddTool(s, "list_storage_classes", "List the StorageClasses a volume may use", func(ctx context.Context, _ empty) (items[config.StorageClass], error) {
		classes, err := c.StorageClasses(ctx)
		return listOf(classes), err
	})
	AddTool(s, "create_volume", "Create a persistent volume in the tenant namespace", c.CreateVolume)
	type resizeInput struct {
		Name string `json:"name"`
		api.ResizeVolumeRequest
	}
	AddTool(s, "resize_volume", "Expand a tenant volume", func(ctx context.Context, in resizeInput) (api.VolumeInfo, error) {
		return c.ResizeVolume(ctx, in.Name, in.ResizeVolumeRequest)
	})
	AddTool(s, "delete_volume", "Delete an unused tenant volume", deleteTool(c.DeleteVolume))
}
