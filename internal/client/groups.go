package client

import (
	"context"
	"net/http"

	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
)

// Groups lists the groups the caller belongs to and which of them is the default group.
func (c *Client) Groups(ctx context.Context) (out []api.GroupMembership, err error) {
	err = c.json(ctx, http.MethodGet, "/groups", nil, &out)
	return
}

// SetDefaultGroup selects one of the caller's memberships as the default group.
func (c *Client) SetDefaultGroup(ctx context.Context, group string) error {
	path, err := resourcePath("/groups", group)
	if err != nil {
		return err
	}
	return c.json(ctx, http.MethodPut, path+"/default", nil, nil)
}
