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
	AddTool(s, "list_artifacts", "List private and approved public artifacts and the datasets a group may mount", func(ctx context.Context, in listInput) ([]api.Artifact, error) {
		return c.ListArtifacts(ctx, in.Type, in.Group)
	})
	AddTool(s, "create_artifact", "Register a private dataset or model with an initial version", c.CreateArtifact)
	type artifactID struct {
		ID string `json:"id"`
	}
	AddTool(s, "new_artifact_version", "Create a private artifact version", func(ctx context.Context, in artifactID) (api.ArtifactVersion, error) {
		return c.NewArtifactVersion(ctx, in.ID)
	})
	AddTool(s, "import_artifact", "Import data into an artifact version", func(ctx context.Context, in struct {
		artifactID
		api.ImportArtifactRequest
	}) (api.ArtifactImport, error) {
		return c.ImportArtifact(ctx, in.ID, in.ImportArtifactRequest)
	})
	type publishInput struct {
		ID string `json:"id"`
		api.PublishArtifactRequest
	}
	AddTool(s, "publish_artifact", "Request publication of a private artifact version", func(ctx context.Context, in publishInput) (api.ArtifactVersion, error) {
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
