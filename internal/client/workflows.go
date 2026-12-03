package client

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strconv"

	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
)

const workflowsPath = "/workflows"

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

// WaitWorkflowWindow returns the status from a single bounded REST wait.
func (c *Client) WaitWorkflowWindow(ctx context.Context, name string, timeoutSeconds int) (out api.WorkflowInfo, err error) {
	if _, err := api.WorkloadWaitTimeout(timeoutSeconds); err != nil {
		return out, err
	}
	path, err := resourcePath(workflowsPath, name)
	if err != nil {
		return out, api.Error{Code: "INVALID_ARGUMENT", Message: "invalid workflow name"}
	}
	err = c.json(ctx, http.MethodGet, path+"/wait?timeout_seconds="+strconv.Itoa(timeoutSeconds), nil, &out)
	return
}

func (c *Client) WaitWorkflow(ctx context.Context, name string) (api.WorkflowInfo, error) {
	for {
		workflow, err := c.WaitWorkflowWindow(ctx, name, api.MaxWorkloadWaitSeconds)
		if err != nil {
			return api.WorkflowInfo{}, fmt.Errorf("waiting for workflow %q: %w", name, err)
		}
		if workflow.Terminal() {
			return workflow, nil
		}
	}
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
