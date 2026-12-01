package client

import (
	"context"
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
