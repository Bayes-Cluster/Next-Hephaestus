package client

import (
	"context"
	"net/http"
	"net/url"
	"strconv"

	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
)

func (c *Client) BillingLedger(ctx context.Context, group string, limit, offset int) (out api.BillingLedger, err error) {
	q := url.Values{}
	if limit > 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	if offset > 0 {
		q.Set("offset", strconv.Itoa(offset))
	}
	if group != "" {
		q.Set("group", group)
	}
	err = c.json(ctx, http.MethodGet, "/billing/ledger?"+q.Encode(), nil, &out)
	return
}

func (c *Client) BillingUsage(ctx context.Context, group, from, to string) (out api.BillingUsage, err error) {
	q := url.Values{"from": {from}, "to": {to}}
	if group != "" {
		q.Set("group", group)
	}
	err = c.json(ctx, http.MethodGet, "/billing/usage?"+q.Encode(), nil, &out)
	return
}

// MonthBillingUsage reads the month-to-date usage buckets for a group; the server defaults
// the window when from and to are absent.
func (c *Client) MonthBillingUsage(ctx context.Context, group string) (api.BillingUsage, error) {
	return c.BillingUsage(ctx, group, "", "")
}
