package client

import (
	"context"
	"net/http"
	"net/url"

	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
)

func (c *Client) ListArtifacts(ctx context.Context, kind, group string) (out []api.Artifact, err error) {
	query := url.Values{}
	if kind != "" {
		query.Set("type", kind)
	}
	if group != "" {
		query.Set("group", group)
	}
	err = c.json(ctx, http.MethodGet, "/artifacts?"+query.Encode(), nil, &out)
	return
}

func (c *Client) GetArtifact(ctx context.Context, id string) (out api.Artifact, err error) {
	path, err := resourcePath("/artifacts", id)
	if err != nil {
		return out, err
	}
	err = c.json(ctx, http.MethodGet, path, nil, &out)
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
