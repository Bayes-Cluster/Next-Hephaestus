package client

import (
	"context"
	"io"
	"net/http"

	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
)

const devPodsPath = "/devpods"
const workflowsPath = "/workflows"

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

func (c *Client) SubmitWorkflow(ctx context.Context, req api.SubmitWorkflowRequest) (out api.WorkflowInfo, err error) {
	err = c.json(ctx, http.MethodPost, workflowsPath, req, &out)
	return
}

func (c *Client) ListWorkflows(ctx context.Context) (out []api.WorkflowInfo, err error) {
	err = c.json(ctx, http.MethodGet, workflowsPath, nil, &out)
	return
}

func (c *Client) GetWorkflow(ctx context.Context, name string) (out api.WorkflowInfo, err error) {
	path, err := resourcePath(workflowsPath, name)
	if err == nil {
		err = c.json(ctx, http.MethodGet, path, nil, &out)
	}
	return
}

func (c *Client) CancelWorkflow(ctx context.Context, name string) error {
	path, err := resourcePath(workflowsPath, name)
	if err != nil {
		return err
	}
	return c.json(ctx, http.MethodPost, path+"/terminate", nil, nil)
}

func (c *Client) DeleteWorkflow(ctx context.Context, name string) error {
	path, err := resourcePath(workflowsPath, name)
	if err != nil {
		return err
	}
	return c.json(ctx, http.MethodDelete, path, nil, nil)
}

func (c *Client) WorkflowLogs(ctx context.Context, name, node string, tail int, follow bool, w io.Writer) error {
	path, err := resourcePath(workflowsPath, name)
	if err != nil {
		return err
	}
	return c.logs(ctx, path, "node", node, tail, follow, w)
}

func (c *Client) Usage(ctx context.Context) (out api.UsageSummary, err error) {
	err = c.json(ctx, http.MethodGet, "/usage", nil, &out)
	return
}
