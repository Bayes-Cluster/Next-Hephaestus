package client

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
)

func (c *Client) StopDevPod(ctx context.Context, name string) (out api.DevPodInfo, err error) {
	path, err := resourcePath(devPodsPath, name)
	if err == nil {
		err = c.json(ctx, http.MethodPost, path+"/stop", nil, &out)
	}
	return
}

func (c *Client) StartDevPod(ctx context.Context, name string) (out api.DevPodInfo, err error) {
	path, err := resourcePath(devPodsPath, name)
	if err == nil {
		err = c.json(ctx, http.MethodPost, path+"/start", nil, &out)
	}
	return
}

// WaitDevPod waits until the DevPod is settled: Running, or stopped for any reason. A
// timeoutSeconds of 0 waits until settled; a positive one, 1 to api.MaxMCPWaitSeconds, is a
// local deadline checked between windows, each of which is a REST wait of at most
// api.MaxWorkloadWaitSeconds bounded by the window plus a grace.
func (c *Client) WaitDevPod(ctx context.Context, name, uid string, timeoutSeconds int) (api.DevPodInfo, error) {
	if timeoutSeconds != 0 {
		if _, err := api.MCPWaitTimeout(timeoutSeconds); err != nil {
			return api.DevPodInfo{}, err
		}
	}
	path, err := resourcePath(devPodsPath, name)
	if err != nil {
		return api.DevPodInfo{}, api.Error{Code: "INVALID_ARGUMENT", Message: "invalid DevPod name"}
	}
	query := url.Values{}
	if uid != "" {
		query.Set("uid", uid)
	}
	return waitUntil(ctx, timeoutSeconds, api.MaxWorkloadWaitSeconds, func(ctx context.Context, seconds int, out *api.DevPodInfo) error {
		query.Set("timeout_seconds", strconv.Itoa(seconds))
		err := c.jsonTimeout(ctx, http.MethodGet, path+"/wait?"+query.Encode(), nil, out, waitWindowDeadline(seconds))
		if err == nil && uid == "" && out.UID != "" {
			// The first observation pins the instance for the remaining windows: the server's
			// own pin resets with each window when the caller named no uid.
			uid = out.UID
			query.Set("uid", uid)
		}
		return err
	}, func(pod api.DevPodInfo) bool { return pod.Settled() })
}

func (c *Client) UpdateDevPod(ctx context.Context, name string, req api.UpdateDevPodRequest) (out api.DevPodInfo, err error) {
	path, err := resourcePath(devPodsPath, name)
	if err == nil {
		err = c.json(ctx, http.MethodPatch, path, req, &out)
	}
	return
}

func (c *Client) DevPodMetrics(ctx context.Context, name string) (out api.WorkloadMetrics, err error) {
	path, err := resourcePath(devPodsPath, name)
	if err == nil {
		err = c.json(ctx, http.MethodGet, path+"/metrics", nil, &out)
	}
	return
}

func (c *Client) ExecDevPod(ctx context.Context, name string, input api.DevPodExecRequest) (out api.DevPodExecResult, err error) {
	path, err := resourcePath(devPodsPath, name)
	if err != nil {
		return out, err
	}
	seconds := input.TimeoutSeconds
	if seconds == 0 {
		seconds = api.DefaultDevPodExecTimeoutSeconds
	}
	seconds = min(max(seconds, 0), api.MaxDevPodExecTimeoutSeconds)
	err = c.jsonTimeout(ctx, http.MethodPost, path+"/exec", input, &out, time.Duration(seconds+30)*time.Second)
	return
}

const devPodsPath = "/devpods"

func (c *Client) DevPodLogs(ctx context.Context, name string, tail int, follow bool, w io.Writer) error {
	path, err := resourcePath(devPodsPath, name)
	if err != nil {
		return err
	}
	return c.logs(ctx, path, "", "", tail, follow, w)
}

func (c *Client) DevPodLogExcerpt(ctx context.Context, name string, tail int, w io.Writer) error {
	return c.DevPodLogs(ctx, name, tail, false, w)
}

func (c *Client) CreateDevPod(ctx context.Context, req api.CreateDevPodRequest) (out api.DevPodInfo, err error) {
	err = c.json(ctx, http.MethodPost, devPodsPath, req, &out)
	return
}

func (c *Client) ListDevPods(ctx context.Context) (out []api.DevPodInfo, err error) {
	err = c.json(ctx, http.MethodGet, devPodsPath, nil, &out)
	return
}

func (c *Client) GetDevPod(ctx context.Context, name string) (out api.DevPodInfo, err error) {
	path, err := resourcePath(devPodsPath, name)
	if err == nil {
		err = c.json(ctx, http.MethodGet, path, nil, &out)
	}
	return
}

func (c *Client) DeleteDevPod(ctx context.Context, name, uid string) error {
	path, err := resourcePath(devPodsPath, name)
	if err != nil {
		return err
	}
	query := url.Values{}
	if uid != "" {
		query.Set("uid", uid)
	}
	if len(query) > 0 {
		path += "?" + query.Encode()
	}
	return c.json(ctx, http.MethodDelete, path, nil, nil)
}
