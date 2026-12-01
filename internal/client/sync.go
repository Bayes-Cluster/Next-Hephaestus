package client

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"time"
)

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
