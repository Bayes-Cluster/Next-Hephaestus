package mcp

import (
	"context"

	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

func addArtifactTools(s *sdk.Server, c Service) {
	type listInput struct {
		Type string `json:"type,omitempty" jsonschema:"dataset or model, omit for both"`
		groupInput
	}
	AddTool(s, "list_artifacts", "Discover personal, public, and shared group artifacts. Approved group versions bind read-only in their owning group", func(ctx context.Context, in listInput) ([]api.Artifact, error) {
		return c.ListArtifacts(ctx, in.Type, in.Group)
	})
	AddTool(s, "create_artifact", "Register a dataset or model. Set group_id to a group you belong to for group ownership, or omit it for personal ownership", c.CreateArtifact)
	type artifactID struct {
		ID string `json:"id"`
	}
	AddTool(s, "new_artifact_version", "Create a private artifact version", func(ctx context.Context, in artifactID) (api.ArtifactVersion, error) {
		return c.NewArtifactVersion(ctx, in.ID)
	})
	AddTool(s, "import_artifact", "Import data into an artifact version. For group artifacts set group to the owning group ID", func(ctx context.Context, in struct {
		artifactID
		api.ImportArtifactRequest
	}) (api.ArtifactImport, error) {
		return c.ImportArtifact(ctx, in.ID, in.ImportArtifactRequest)
	})
	type publishInput struct {
		ID string `json:"id"`
		api.PublishArtifactRequest
	}
	AddTool(s, "publish_artifact", "Publish by artifact ID and version. Group publication copies directly for group sharing; personal publication follows public approval policy", func(ctx context.Context, in publishInput) (api.ArtifactVersion, error) {
		return c.PublishArtifact(ctx, in.ID, in.PublishArtifactRequest)
	})
	type deleteInput struct {
		ID string `json:"id"`
	}
	AddTool(s, "delete_artifact", "Remove an artifact from the registry", func(ctx context.Context, in deleteInput) (map[string]bool, error) {
		err := c.DeleteArtifact(ctx, in.ID)
		return map[string]bool{"deleted": err == nil}, err
	})
}
