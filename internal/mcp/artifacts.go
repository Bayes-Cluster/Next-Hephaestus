package mcp

import (
	"context"

	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

type artifactID struct {
	ID string `json:"id"`
}

func addArtifactTools(s *sdk.Server, c Service) {
	AddTool(s, "list_artifacts", "Discover artifacts you may use, one row per artifact with the versions you may see, bind and publish. Acts under one group, your default unless group names another: it lists your personal artifacts, that group's artifacts and public artifacts. Filters by type, name text, tag and visibility narrow those artifacts before they are searched and paged. Returns one page and the total number of matches", func(ctx context.Context, in struct {
		api.ArtifactListOptions
		groupInput
	}) (api.ArtifactPage, error) {
		return c.ListArtifacts(ctx, in.ArtifactListOptions, in.Group)
	})
	AddTool(s, "create_artifact", "Register a dataset or model. Set group_id to a group you belong to for group ownership, or omit it for personal ownership. A description and tags make it findable in list_artifacts", c.CreateArtifact)
	AddTool(s, "update_artifact", "Change the description or tags of an artifact you created. Omit a field to keep its value and pass an empty tags list to remove every tag", func(ctx context.Context, in struct {
		artifactID
		api.ArtifactPatch
	}) (api.Artifact, error) {
		return c.UpdateArtifact(ctx, in.ID, in.ArtifactPatch)
	})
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
