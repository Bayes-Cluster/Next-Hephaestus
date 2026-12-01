package client

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
)

func (c *Client) Events(ctx context.Context, after int64, limit int) (out []api.PlatformEvent, err error) {
	query := url.Values{"after": {strconv.FormatInt(after, 10)}}
	if limit != 0 {
		query.Set("limit", strconv.Itoa(limit))
	}
	err = c.json(ctx, http.MethodGet, "/events?"+query.Encode(), nil, &out)
	return
}

func (c *Client) FollowEvents(ctx context.Context, after int64, emit func(api.PlatformEvent) error) error {
	query := url.Values{"after": {strconv.FormatInt(after, 10)}}
	resp, err := c.request(ctx, http.MethodGet, "/events/stream?"+query.Encode(), nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		return fmt.Errorf("server did not return an SSE stream")
	}
	return readSSE(resp.Body, func(_ string, data []byte) error {
		var event api.PlatformEvent
		if err := json.Unmarshal(data, &event); err != nil {
			return err
		}
		return emit(event)
	})
}
