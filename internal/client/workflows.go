package client

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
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

// WaitWorkflowWindow waits until the workflow is terminal. A timeoutSeconds of 0 waits until
// terminal; a positive one, 1 to api.MaxMCPWaitSeconds, is a local deadline checked between
// windows, each of which is a REST wait of at most api.MaxWorkloadWaitSeconds bounded by the
// window plus a grace. The context's expected uid names the run in every window: a same-name
// rebuild answers CONFLICT instead of being silently followed.
func (c *Client) WaitWorkflowWindow(ctx context.Context, name string, timeoutSeconds int) (out api.WorkflowInfo, err error) {
	if timeoutSeconds != 0 {
		if _, err := api.MCPWaitTimeout(timeoutSeconds); err != nil {
			return out, err
		}
	}
	path, err := resourcePath(workflowsPath, name)
	if err != nil {
		return out, api.Error{Code: "INVALID_ARGUMENT", Message: "invalid workflow name"}
	}
	query := url.Values{}
	if uid := api.ExpectedJobUID(ctx); uid != "" {
		query.Set("uid", uid)
	}
	return waitUntil(ctx, timeoutSeconds, api.MaxWorkloadWaitSeconds, func(ctx context.Context, seconds int, out *api.WorkflowInfo) error {
		query.Set("timeout_seconds", strconv.Itoa(seconds))
		err := c.jsonTimeout(ctx, http.MethodGet, path+"/wait?"+query.Encode(), nil, out, waitWindowDeadline(seconds))
		if err == nil && query.Get("uid") == "" && out.UID != "" {
			// The first observation pins the run for the remaining windows: the server's own
			// pin resets with each window when the caller named no uid.
			query.Set("uid", out.UID)
		}
		return err
	}, func(workflow api.WorkflowInfo) bool { return workflow.Terminal() })
}

// WaitWorkflow waits until the workflow is terminal, without a local deadline.
func (c *Client) WaitWorkflow(ctx context.Context, name string) (api.WorkflowInfo, error) {
	workflow, err := c.WaitWorkflowWindow(ctx, name, 0)
	if err != nil {
		return api.WorkflowInfo{}, fmt.Errorf("waiting for workflow %q: %w", name, err)
	}
	return workflow, nil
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
