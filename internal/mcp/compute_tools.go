package mcp

import (
	"context"
	"errors"
	"strings"

	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

type workflowLogsInput struct {
	Name      string `json:"name"`
	Node      string `json:"node,omitempty"`
	TailLines *int   `json:"tail_lines,omitempty" jsonschema:"Recent lines to return; defaults to 200"`
}

func addComputeTools(s *sdk.Server, c Service) {
	AddTool(s, "get_devpod_logs", "Read recent DevPod logs", func(ctx context.Context, in struct {
		Name      string `json:"name"`
		TailLines *int   `json:"tail_lines,omitempty" jsonschema:"Recent lines to return; defaults to 200"`
	}) (logsOutput, error) {
		tail := api.DefaultTailLines
		if in.TailLines != nil {
			tail = *in.TailLines
		}
		var out strings.Builder
		excerpt := &logExcerpt{w: &out, remaining: 1 << 20}
		if err := c.DevPodLogExcerpt(ctx, in.Name, tail, excerpt); err != nil {
			return logsOutput{}, err
		}
		return logsOutput{Logs: out.String(), Truncated: excerpt.remaining == 0}, nil
	})
	AddTool(s, "create_devpod", "Create an interactive development pod. on_idle delete removes the DevPod once it stays idle for idle_timeout_minutes; max_runtime_minutes stops it after that running time, 0 uses the platform default and a negative value turns the limit off", c.CreateDevPod)
	AddTool(s, "list_devpods", "List interactive development pods", func(ctx context.Context, _ empty) (items[api.DevPodInfo], error) {
		pods, err := c.ListDevPods(ctx)
		return listOf(pods), err
	})
	AddTool(s, "get_devpod", "Read a development pod and its admission state", func(ctx context.Context, in jobInput) (api.DevPodInfo, error) { return c.GetDevPod(ctx, in.Name) })
	AddTool(s, "delete_devpod", "Delete a development pod and retain its workspace", func(ctx context.Context, in struct {
		jobInput
		UID string `json:"uid,omitempty" jsonschema:"Expected live DevPod UID; a mismatch refuses the delete"`
	}) (map[string]string, error) {
		if err := c.DeleteDevPod(ctx, in.Name, in.UID); err != nil {
			return nil, err
		}
		return map[string]string{"name": in.Name, "status": "deleted"}, nil
	})
	AddTool(s, "stop_devpod", "Stop a DevPod and retain its workspace", func(ctx context.Context, in jobInput) (api.DevPodInfo, error) {
		return c.StopDevPod(ctx, in.Name)
	})
	AddTool(s, "start_devpod", "Start a stopped DevPod", func(ctx context.Context, in jobInput) (api.DevPodInfo, error) {
		return c.StartDevPod(ctx, in.Name)
	})
	AddTool(s, "wait_for_devpod", "Wait for a development pod to run or stop, or return its latest status at the timeout", func(ctx context.Context, in struct {
		Name           string `json:"name"`
		UID            string `json:"uid,omitempty" jsonschema:"Expected live DevPod UID"`
		TimeoutSeconds int    `json:"timeout_seconds" jsonschema:"Maximum wait in seconds (1 to 300; a timeout returns the latest status)"`
	}) (api.DevPodInfo, error) {
		if _, err := api.MCPWaitTimeout(in.TimeoutSeconds); err != nil {
			return api.DevPodInfo{}, err
		}
		pod, err := c.WaitDevPod(ctx, in.Name, in.UID, in.TimeoutSeconds)
		// The client's deadline is a result, not a failure, when it holds an observation and
		// the caller itself did not go away.
		if errors.Is(err, context.DeadlineExceeded) && pod.Name != "" && ctx.Err() == nil {
			err = nil
		}
		return pod, err
	})
	AddTool(s, "get_devpod_metrics", "Read DevPod metrics", func(ctx context.Context, in jobInput) (api.WorkloadMetrics, error) {
		return c.DevPodMetrics(ctx, in.Name)
	})
	AddTool(s, "update_devpod", "Update a DevPod's compute flavor, idle policy, runtime limit, or preview ports and retain its workspace. max_runtime_minutes: 0 uses the platform default, a negative value turns the limit off. ports: omit to keep, empty to clear; changing ports takes effect without a restart, changing the flavor restarts the DevPod", func(ctx context.Context, in struct {
		jobInput
		api.UpdateDevPodRequest
	}) (api.DevPodInfo, error) {
		return c.UpdateDevPod(ctx, in.Name, in.UpdateDevPodRequest)
	})
	AddTool(s, "exec_in_devpod", "Run a non-interactive argv command and return bounded stdout, stderr, exit code and timing", func(ctx context.Context, in struct {
		jobInput
		api.DevPodExecRequest
	}) (api.DevPodExecResult, error) {
		return c.ExecDevPod(ctx, in.Name, in.DevPodExecRequest)
	})

	AddTool(s, "list_workflows", "List Argo workflows", func(ctx context.Context, _ empty) (items[api.WorkflowInfo], error) {
		workflows, err := c.ListWorkflows(ctx)
		return listOf(workflows), err
	})
	AddTool(s, "get_workflow", "Read an Argo workflow and its node status", func(ctx context.Context, in jobInput) (api.WorkflowInfo, error) { return c.GetWorkflow(ctx, in.Name) })
	AddTool(s, "wait_for_workflow", "Wait for an Argo workflow to finish or return its latest status at the timeout", func(ctx context.Context, in struct {
		Name           string `json:"name"`
		UID            string `json:"uid,omitempty" jsonschema:"Expected live workflow UID; a rebuild under the same name refuses the wait"`
		TimeoutSeconds int    `json:"timeout_seconds" jsonschema:"Maximum wait in seconds (1 to 300; a timeout returns the latest status)"`
	}) (api.WorkflowInfo, error) {
		if _, err := api.MCPWaitTimeout(in.TimeoutSeconds); err != nil {
			return api.WorkflowInfo{}, err
		}
		workflow, err := c.WaitWorkflowWindow(api.WithExpectedJobUID(ctx, in.UID), in.Name, in.TimeoutSeconds)
		// The client's deadline is a result, not a failure, when it holds an observation and
		// the caller itself did not go away.
		if errors.Is(err, context.DeadlineExceeded) && workflow.Name != "" && ctx.Err() == nil {
			err = nil
		}
		return workflow, err
	})
	AddTool(s, "cancel_workflow", "Request termination of an Argo workflow and retain its record", func(ctx context.Context, in jobInput) (map[string]string, error) {
		if err := c.CancelWorkflow(ctx, in.Name); err != nil {
			return nil, err
		}
		return map[string]string{"name": in.Name, "status": "termination_requested"}, nil
	})
	AddTool(s, "delete_workflow", "Delete an Argo workflow and its pods", deleteTool(c.DeleteWorkflow))
	AddTool(s, "get_usage", "Read a group's active workload counts, quotas, and isolation profiles", func(ctx context.Context, in groupInput) (api.UsageSummary, error) {
		return c.Usage(ctx, in.Group)
	})
	AddTool(s, "get_workflow_logs", "Read recent logs from Argo workflow nodes", func(ctx context.Context, in workflowLogsInput) (logsOutput, error) {
		tail := api.DefaultTailLines
		if in.TailLines != nil {
			tail = *in.TailLines
		}
		var out strings.Builder
		excerpt := &logExcerpt{w: &out, remaining: 1 << 20}
		if err := c.WorkflowLogs(ctx, in.Name, in.Node, tail, false, excerpt); err != nil {
			return logsOutput{}, err
		}
		return logsOutput{Logs: out.String(), Truncated: excerpt.remaining == 0}, nil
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
