package mcp

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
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

type workflowLogsInput struct {
	Name      string `json:"name"`
	Node      string `json:"node,omitempty"`
	TailLines *int   `json:"tail_lines,omitempty"`
}

func addPhaseTools(s *sdk.Server, c *Client, localGit bool) {
	addTool(s, "create_devpod", "Create an interactive development pod", c.CreateDevPod)
	addTool(s, "list_devpods", "List interactive development pods", func(ctx context.Context, _ empty) ([]api.DevPodInfo, error) { return c.ListDevPods(ctx) })
	addTool(s, "get_devpod", "Read a development pod and its admission state", func(ctx context.Context, in jobInput) (api.DevPodInfo, error) { return c.GetDevPod(ctx, in.Name) })
	addTool(s, "delete_devpod", "Delete a development pod and retain its workspace", deleteTool(c.DeleteDevPod))
	addTool(s, "stop_devpod", "Stop a DevPod and retain its workspace", func(ctx context.Context, in jobInput) (api.DevPodInfo, error) {
		return c.StopDevPod(ctx, in.Name)
	})
	addTool(s, "start_devpod", "Start a stopped DevPod", func(ctx context.Context, in jobInput) (api.DevPodInfo, error) {
		return c.StartDevPod(ctx, in.Name)
	})
	addTool(s, "get_devpod_metrics", "Read DevPod metrics", func(ctx context.Context, in jobInput) (api.WorkloadMetrics, error) {
		return c.DevPodMetrics(ctx, in.Name)
	})
	addTool(s, "update_devpod", "Update a DevPod's compute flavor or idle policy and retain its workspace", func(ctx context.Context, in struct {
		jobInput
		api.UpdateDevPodRequest
	}) (api.DevPodInfo, error) {
		return c.UpdateDevPod(ctx, in.Name, in.UpdateDevPodRequest)
	})
	addTool(s, "exec_in_devpod", "Run a non-interactive argv command and return bounded stdout, stderr, exit code and timing", func(ctx context.Context, in struct {
		jobInput
		api.DevPodExecRequest
	}) (api.DevPodExecResult, error) {
		return c.ExecDevPod(ctx, in.Name, in.DevPodExecRequest)
	})
	const workflowDescription = "Submit an Argo container workflow with sequential steps, a DAG, or a manifest"
	if localGit {
		addTool(s, "submit_workflow", workflowDescription, func(ctx context.Context, in struct {
			api.SubmitWorkflowRequest
			IncludeDirtyDiff      bool   `json:"include_dirty_diff,omitempty"`
			WorkingDir            string `json:"working_dir,omitempty" jsonschema:"Local Git checkout for repository and commit"`
			UseLocalGitCredential bool   `json:"use_local_git_credential,omitempty" jsonschema:"Look up a credential using the local Git helper for this checkout"`
		}) (api.WorkflowInfo, error) {
			req := in.SubmitWorkflowRequest
			if in.IncludeDirtyDiff && in.WorkingDir == "" {
				return api.WorkflowInfo{}, fmt.Errorf("include_dirty_diff requires working_dir")
			}
			if in.UseLocalGitCredential && in.WorkingDir == "" {
				return api.WorkflowInfo{}, fmt.Errorf("use_local_git_credential requires working_dir")
			}
			if in.WorkingDir != "" {
				git, err := GitContext(ctx, in.WorkingDir, in.IncludeDirtyDiff)
				if err != nil {
					return api.WorkflowInfo{}, err
				}
				req.RepoURL, req.Commit, req.Patch = git.RepoURL, git.CommitSHA, git.Patch
				if in.UseLocalGitCredential {
					ctx = WithLocalGitCredential(ctx, in.WorkingDir, req.RepoURL, localGitWarning)
				}
			}
			return c.SubmitWorkflow(ctx, req)
		})
	} else {
		addTool(s, "submit_workflow", workflowDescription, c.SubmitWorkflow)
	}
	addTool(s, "list_workflows", "List Argo workflows", func(ctx context.Context, _ empty) ([]api.WorkflowInfo, error) { return c.ListWorkflows(ctx) })
	addTool(s, "get_workflow", "Read an Argo workflow and its node status", func(ctx context.Context, in jobInput) (api.WorkflowInfo, error) { return c.GetWorkflow(ctx, in.Name) })
	addTool(s, "cancel_workflow", "Request termination of an Argo workflow and retain its record", func(ctx context.Context, in jobInput) (map[string]string, error) {
		if err := c.CancelWorkflow(ctx, in.Name); err != nil {
			return nil, err
		}
		return map[string]string{"name": in.Name, "status": "termination_requested"}, nil
	})
	addTool(s, "delete_workflow", "Delete an Argo workflow and its pods", deleteTool(c.DeleteWorkflow))
	addTool(s, "get_usage", "Read active workload counts, quotas, and isolation profiles", func(ctx context.Context, _ empty) (api.UsageSummary, error) { return c.Usage(ctx) })
	sdk.AddTool(s, &sdk.Tool{Name: "get_workflow_logs", Description: "Read recent logs from Argo workflow nodes"}, func(ctx context.Context, _ *sdk.CallToolRequest, in workflowLogsInput) (*sdk.CallToolResult, any, error) {
		tail := api.DefaultTailLines
		if in.TailLines != nil {
			tail = *in.TailLines
		}
		var out strings.Builder
		if err := c.WorkflowLogs(ctx, in.Name, in.Node, tail, false, &logExcerpt{w: &out, remaining: 1 << 20}); err != nil {
			return nil, nil, err
		}
		return textResult(out.String()), nil, nil
	})
}

func deleteTool(run func(context.Context, string) error) func(context.Context, jobInput) (map[string]string, error) {
	return func(ctx context.Context, in jobInput) (map[string]string, error) {
		if err := run(ctx, in.Name); err != nil {
			return nil, err
		}
		return map[string]string{"name": in.Name, "status": "deleted"}, nil
	}
}
