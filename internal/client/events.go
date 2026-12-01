package client

import (
	"bufio"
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
	scanner := bufio.NewScanner(resp.Body)
	var data string
	for scanner.Scan() {
		line := scanner.Text()
		if value, ok := strings.CutPrefix(line, "data:"); ok {
			data = strings.TrimSpace(value)
		}
		if line == "" && data != "" {
			var event api.PlatformEvent
			if err := json.Unmarshal([]byte(data), &event); err != nil {
				return err
			}
			if err := emit(event); err != nil {
				return err
			}
			data = ""
		}
	}
	return scanner.Err()
}
