package client

import (
	"context"
	"net/http"
	"net/url"
	"strconv"

	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
)

// ListArtifacts reads one page of the listing that acts under a group. A limit of zero leaves
// the page size to the server.
func (c *Client) ListArtifacts(ctx context.Context, opt api.ArtifactListOptions, group string) (out api.ArtifactPage, err error) {
	query := url.Values{}
	for key, value := range map[string]string{"type": opt.Type, "q": opt.Query, "tag": opt.Tag, "visibility": opt.Visibility, "group": group} {
		if value != "" {
			query.Set(key, value)
		}
	}
	if opt.Limit > 0 {
		query.Set("limit", strconv.Itoa(opt.Limit))
	}
	if opt.Offset > 0 {
		query.Set("offset", strconv.Itoa(opt.Offset))
	}
	err = c.json(ctx, http.MethodGet, "/artifacts?"+query.Encode(), nil, &out)
	return
}

// AllArtifacts reads every artifact of the listing under a group that matches the options, one
// page after another.
func (c *Client) AllArtifacts(ctx context.Context, opt api.ArtifactListOptions, group string) ([]api.Artifact, error) {
	var out []api.Artifact
	for {
		page, err := c.ListArtifacts(ctx, opt, group)
		if err != nil {
			return nil, err
		}
		out = append(out, page.Artifacts...)
		if opt.Offset += len(page.Artifacts); len(page.Artifacts) == 0 || opt.Offset >= page.Total {
			return out, nil
		}
	}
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

func (c *Client) UpdateArtifact(ctx context.Context, id string, req api.ArtifactPatch) (out api.Artifact, err error) {
	path, err := resourcePath("/artifacts", id)
	if err != nil {
		return out, err
	}
	err = c.json(ctx, http.MethodPatch, path, req, &out)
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

// SaveJobArtifact stores the run directory that the finished job named by UID retained as the
// next version of an artifact, creating the artifact when its owner has none of that name. The
// transfer is charged to the named group. A retry with the same idempotency key returns the
// version the first request stored instead of saving again.
func (c *Client) SaveJobArtifact(ctx context.Context, uid string, req api.SaveJobArtifactRequest, group string) (out api.ArtifactImport, err error) {
	path, err := resourcePath("/job-history", uid)
	if err != nil {
		return out, err
	}
	err = c.json(ctx, http.MethodPost, path+"/artifact"+groupQuery(group), req, &out)
	return out, err
}

// RetryArchiveRecovery resumes an artifact import whose archive recovery is paused.
func (c *Client) RetryArchiveRecovery(ctx context.Context, id string, version int, group string) (map[string]string, error) {
	path, err := resourcePath("/artifacts", id)
	if err != nil {
		return nil, err
	}
	body := struct {
		Version int    `json:"version"`
		Group   string `json:"group,omitempty"`
	}{Version: version, Group: group}
	if err := c.json(ctx, http.MethodPost, path+"/retry-recovery", body, nil); err != nil {
		return nil, err
	}
	return map[string]string{"id": id, "status": "recovery_requested"}, nil
}

func (c *Client) artifactAction(ctx context.Context, id, suffix string, body, out any) error {
	path, err := resourcePath("/artifacts", id)
	if err != nil {
		return err
	}
	return c.json(ctx, http.MethodPost, path+suffix, body, out)
}

// UnpublishArtifact returns every approved version of the artifact to private.
func (c *Client) UnpublishArtifact(ctx context.Context, id string) error {
	path, err := resourcePath("/artifacts", id)
	if err != nil {
		return err
	}
	return c.json(ctx, http.MethodPost, path+"/unpublish", nil, nil)
}

// DeleteArtifactVersion soft-deletes a private, failed or rejected version; its number is
// never reused.
func (c *Client) DeleteArtifactVersion(ctx context.Context, id string, version int) error {
	path, err := resourcePath("/artifacts", id)
	if err != nil {
		return err
	}
	return c.json(ctx, http.MethodDelete, path+"/versions/"+strconv.Itoa(version), nil, nil)
}

func (c *Client) DeleteArtifact(ctx context.Context, id string) error {
	path, err := resourcePath("/artifacts", id)
	if err != nil {
		return err
	}
	return c.json(ctx, http.MethodDelete, path, nil, nil)
}
