package client

import (
	"context"
	"net/http"
	"net/url"
	"strconv"

	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
)

func (c *Client) BillingLedger(ctx context.Context, limit, offset int) (out api.BillingLedger, err error) {
	q := url.Values{"limit": {strconv.Itoa(limit)}, "offset": {strconv.Itoa(offset)}}
	err = c.json(ctx, http.MethodGet, "/billing/ledger?"+q.Encode(), nil, &out)
	return
}

func (c *Client) BillingUsage(ctx context.Context, from, to string) (out api.BillingUsage, err error) {
	q := url.Values{"from": {from}, "to": {to}}
	err = c.json(ctx, http.MethodGet, "/billing/usage?"+q.Encode(), nil, &out)
	return
}
