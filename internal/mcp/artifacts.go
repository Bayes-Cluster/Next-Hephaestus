package mcp

import (
	"context"

	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

type artifactID struct {
	ID string `json:"id"`
}

// updateArtifactInput keeps the REST PATCH's tags semantics out of the generated schema: a nil
// Tags keeps the tags, an empty list removes every tag, and the schema stops marking tags as
// required. api.ArtifactPatch itself must keep sending tags unconditionally.
type updateArtifactInput struct {
	ID          string    `json:"id"`
	Description *string   `json:"description,omitempty" jsonschema:"Plain text of at most 1024 characters. Omit to keep the stored description"`
	Tags        *[]string `json:"tags,omitempty" jsonschema:"Up to 20 lowercase DNS labels, such as llm or computer-vision. Omit to keep the stored tags; an empty list removes every tag"`
}

func addArtifactTools(s *sdk.Server, c Service) {
	AddTool(s, "list_artifacts", "Discover artifacts you may use, one row per artifact with the versions you may see, bind and publish. Acts under one group, your default unless group names another: it lists your personal artifacts, that group's artifacts and public artifacts. Filters by type, name text, tag and visibility narrow those artifacts before they are searched and paged. Returns one page and the total number of matches", func(ctx context.Context, in struct {
		api.ArtifactListOptions
		groupInput
	}) (api.ArtifactPage, error) {
		return c.ListArtifacts(ctx, in.ArtifactListOptions, in.Group)
	})
	AddTool(s, "get_artifact", "Read one artifact by ID with its versions and import states", func(ctx context.Context, in artifactID) (api.Artifact, error) {
		return c.GetArtifact(ctx, in.ID)
	})
	AddTool(s, "create_artifact", "Register a dataset or model. Set group_id to a group you belong to for group ownership, or omit it for personal ownership. A description and tags make it findable in list_artifacts", c.CreateArtifact)
	AddTool(s, "update_artifact", "Change the description or tags of an artifact you created. Omit a field to keep its value and pass an empty tags list to remove every tag", func(ctx context.Context, in updateArtifactInput) (api.Artifact, error) {
		var tags []string
		if in.Tags != nil {
			tags = *in.Tags
		}
		return c.UpdateArtifact(ctx, in.ID, api.ArtifactPatch{Description: in.Description, Tags: tags})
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
	AddTool(s, "save_job_artifact", "Save the run directory of a finished job as the next version of an artifact, creating the artifact when needed: the group is charged for the copy, and owns the artifact this creates only with group_owned. The version reports an import until the copy Job ends; a retry with the same idempotency_key returns the version the first save stored", func(ctx context.Context, in struct {
		UID            string   `json:"uid" jsonschema:"UID of the finished job whose run directory is saved"`
		Name           string   `json:"name"`
		Type           string   `json:"type" jsonschema:"dataset or model"`
		Group          string   `json:"group,omitempty" jsonschema:"Group to charge and queue under. Defaults to your default group"`
		GroupOwned     bool     `json:"group_owned,omitempty" jsonschema:"Register a new artifact as group-owned by the job's group; requires group"`
		Description    string   `json:"description,omitempty"`
		Tags           []string `json:"tags,omitempty"`
		IdempotencyKey string   `json:"idempotency_key" jsonschema:"Unique per save. A retry with the same key returns the version the first save stored"`
	}) (api.ArtifactImport, error) {
		if in.GroupOwned && in.Group == "" {
			return api.ArtifactImport{}, api.Error{Code: "INVALID_ARGUMENT", Message: "group_owned requires group"}
		}
		groupID := ""
		if in.GroupOwned {
			groupID = in.Group
		}
		req := api.SaveJobArtifactRequest{
			CreateArtifactRequest: api.CreateArtifactRequest{
				Name: in.Name, Type: in.Type, GroupID: groupID, Description: in.Description, Tags: in.Tags,
			},
			IdempotencyKey: in.IdempotencyKey,
		}
		return c.SaveJobArtifact(ctx, in.UID, req, in.Group)
	})
	AddTool(s, "retry_archive_recovery", "Resume an artifact import whose archive recovery is paused", func(ctx context.Context, in struct {
		ID      string `json:"id" jsonschema:"ID of the artifact whose version is paused"`
		Version int    `json:"version" jsonschema:"Version to resume"`
		Group   string `json:"group,omitempty" jsonschema:"Group to charge and queue under. Defaults to your default group"`
	}) (map[string]string, error) {
		return c.RetryArchiveRecovery(ctx, in.ID, in.Version, in.Group)
	})
	type deleteInput struct {
		ID string `json:"id"`
	}
	AddTool(s, "delete_artifact", "Remove an artifact from the registry", func(ctx context.Context, in deleteInput) (map[string]bool, error) {
		err := c.DeleteArtifact(ctx, in.ID)
		return map[string]bool{"deleted": err == nil}, err
	})
	AddTool(s, "unpublish_artifact", "Return every approved version of the artifact to private; published files stay on disk for workloads already running, and a platform admin may unpublish any artifact", func(ctx context.Context, in deleteInput) (map[string]bool, error) {
		err := c.UnpublishArtifact(ctx, in.ID)
		return map[string]bool{"unpublished": err == nil}, err
	})
	AddTool(s, "delete_artifact_version", "Soft-delete a private, failed or rejected version; the number is never reused and no file is removed", func(ctx context.Context, in struct {
		ID      string `json:"id"`
		Version int    `json:"version"`
	}) (map[string]bool, error) {
		err := c.DeleteArtifactVersion(ctx, in.ID, in.Version)
		return map[string]bool{"deleted": err == nil}, err
	})
}
