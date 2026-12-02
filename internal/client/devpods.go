package client

import (
	"context"
	"io"
	"net/http"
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

func (c *Client) ResizeDevPod(ctx context.Context, name, flavor string) (api.DevPodInfo, error) {
	return c.UpdateDevPod(ctx, name, api.UpdateDevPodRequest{Flavor: flavor})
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

func (c *Client) DeleteDevPod(ctx context.Context, name string) error {
	path, err := resourcePath(devPodsPath, name)
	if err != nil {
		return err
	}
	return c.json(ctx, http.MethodDelete, path, nil, nil)
}
