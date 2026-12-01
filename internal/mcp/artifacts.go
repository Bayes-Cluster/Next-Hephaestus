package mcp

import (
	"context"
	"net/http"
	"net/url"

	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

func (c *Client) ListArtifacts(ctx context.Context, kind string) (out []api.Artifact, err error) {
	err = c.json(ctx, http.MethodGet, "/artifacts?type="+url.QueryEscape(kind), nil, &out)
	return
}

func (c *Client) CreateArtifact(ctx context.Context, req api.CreateArtifactRequest) (out api.Artifact, err error) {
	err = c.json(ctx, http.MethodPost, "/artifacts", req, &out)
	return
}

func (c *Client) NewArtifactVersion(ctx context.Context, id string) (out api.ArtifactVersion, err error) {
	err = c.artifactAction(ctx, id, "/versions", nil, &out)
	return
}

func (c *Client) PublishArtifact(ctx context.Context, id string, req api.PublishArtifactRequest) (out api.ArtifactVersion, err error) {
	err = c.artifactAction(ctx, id, "/publish", req, &out)
	return
}

func (c *Client) ImportArtifact(ctx context.Context, id string, req api.ImportArtifactRequest) (out api.ArtifactImport, err error) {
	err = c.artifactAction(ctx, id, "/import", req, &out)
	return
}

func (c *Client) artifactAction(ctx context.Context, id, suffix string, body, out any) error {
	path, err := resourcePath("/artifacts", id)
	if err != nil {
		return err
	}
	return c.json(ctx, http.MethodPost, path+suffix, body, out)
}

func (c *Client) DeleteArtifact(ctx context.Context, id string) error {
	path, err := resourcePath("/artifacts", id)
	if err != nil {
		return err
	}
	return c.json(ctx, http.MethodDelete, path, nil, nil)
}

func addArtifactTools(s *sdk.Server, c *Client) {
	type listInput struct {
		Type string `json:"type,omitempty" jsonschema:"dataset or model, omit for both"`
	}
	addTool(s, "list_artifacts", "List private and approved public artifacts", func(ctx context.Context, in listInput) ([]api.Artifact, error) {
		return c.ListArtifacts(ctx, in.Type)
	})
	addTool(s, "create_artifact", "Register a private dataset or model with an initial version", c.CreateArtifact)
	type artifactID struct {
		ID string `json:"id"`
	}
	addTool(s, "new_artifact_version", "Create a private artifact version", func(ctx context.Context, in artifactID) (api.ArtifactVersion, error) {
		return c.NewArtifactVersion(ctx, in.ID)
	})
	addTool(s, "import_artifact", "Import data into an artifact version", func(ctx context.Context, in struct {
		artifactID
		api.ImportArtifactRequest
	}) (api.ArtifactImport, error) {
		return c.ImportArtifact(ctx, in.ID, in.ImportArtifactRequest)
	})
	type publishInput struct {
		ID string `json:"id"`
		api.PublishArtifactRequest
	}
	addTool(s, "publish_artifact", "Request publication of a private artifact version", func(ctx context.Context, in publishInput) (api.ArtifactVersion, error) {
		return c.PublishArtifact(ctx, in.ID, in.PublishArtifactRequest)
	})
	type deleteInput struct {
		ID string `json:"id"`
	}
	addTool(s, "delete_artifact", "Remove an artifact from the registry", func(ctx context.Context, in deleteInput) (map[string]bool, error) {
		err := c.DeleteArtifact(ctx, in.ID)
		return map[string]bool{"deleted": err == nil}, err
	})
}
