package client

import (
	"context"
	"net/http"
	"net/url"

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

// GetGroup reads one group with its members. The caller must be a platform or group
// administrator.
func (c *Client) GetGroup(ctx context.Context, group string) (out api.Group, err error) {
	path, err := resourcePath("/groups", group)
	if err != nil {
		return out, err
	}
	err = c.json(ctx, http.MethodGet, path, nil, &out)
	return out, err
}

// LookupGroupMembers finds active tenants by username for a group administrator adding a member.
func (c *Client) LookupGroupMembers(ctx context.Context, group, q string) (out []api.GroupMemberCandidate, err error) {
	path, err := resourcePath("/groups", group)
	if err != nil {
		return out, err
	}
	err = c.json(ctx, http.MethodGet, path+"/member-lookup?q="+url.QueryEscape(q), nil, &out)
	return out, err
}

// SetGroupMember adds a member or changes their role.
func (c *Client) SetGroupMember(ctx context.Context, group, tenant, role string) error {
	path, err := resourcePath("/groups", group)
	if err != nil {
		return err
	}
	return c.json(ctx, http.MethodPut, path+"/members/"+url.PathEscape(tenant), api.SetGroupMemberRequest{Role: role}, nil)
}

// RemoveGroupMember revokes a membership.
func (c *Client) RemoveGroupMember(ctx context.Context, group, tenant string) error {
	path, err := resourcePath("/groups", group)
	if err != nil {
		return err
	}
	return c.json(ctx, http.MethodDelete, path+"/members/"+url.PathEscape(tenant), nil, nil)
}
