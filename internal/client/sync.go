package client

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/url"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/workspacesync"
)

// SyncWorkspace uploads the files that Git ignore rules keep from localDir to dest in a DevPod,
// and returns how many it sent.
func (c *Client) SyncWorkspace(ctx context.Context, name, dest, localDir string) (int, error) {
	source, err := workspacesync.OpenSource(ctx, localDir)
	if err != nil {
		return 0, err
	}
	defer source.Close()
	archive, _, count, err := source.Changes(ctx, nil)
	if err != nil {
		return 0, err
	}
	if count > 0 {
		err = c.SyncDevPod(ctx, name, dest, bytes.NewReader(archive))
	}
	return count, err
}

func (c *Client) SyncDevPod(ctx context.Context, name, dest string, archive io.Reader) error {
	path, err := resourcePath(devPodsPath, name)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	address := c.base + "/api/v1" + path + "/sync?" + url.Values{"dest": {dest}}.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, address, archive)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-tar")
	if c.tokens != nil {
		bearer, _, err := c.tokens(ctx)
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	resp, err := c.do(req)
	if err != nil {
		return err
	}
	return resp.Body.Close()
}
