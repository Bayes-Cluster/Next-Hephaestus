package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/buildinfo"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

type empty struct{}
type jobInput struct {
	Name string `json:"name"`
}
type jobInstanceInput struct {
	Name string `json:"name"`
	UID  string `json:"uid,omitempty" jsonschema:"Expected live job UID"`
}
type jobWaitInput struct {
	UID            string `json:"uid,omitempty" jsonschema:"Expected live job UID"`
	Name           string `json:"name"`
	TimeoutSeconds int    `json:"timeout_seconds" jsonschema:"Maximum wait in seconds (1 to 300)"`
}
type eventsInput struct {
	After int64 `json:"after,omitempty" jsonschema:"Return events with IDs greater than this cursor"`
	Limit int   `json:"limit,omitempty"`
}
type logsInput struct {
	Group     string `json:"group,omitempty" jsonschema:"Group to read logs from"`
	UID       string `json:"uid,omitempty" jsonschema:"Expected live job UID"`
	Name      string `json:"name"`
	Pod       string `json:"pod,omitempty"`
	TailLines *int   `json:"tail_lines,omitempty"`
}
type groupInput struct {
	Group string `json:"group,omitempty" jsonschema:"Group to read. Defaults to your default group"`
}
type defaultGroupInput struct {
	Group string `json:"group" jsonschema:"Group to use. Run list_groups to see your groups"`
}

func NewServer(c Service, registerSubmissions func(*sdk.Server)) *sdk.Server {
	server := sdk.NewServer(&sdk.Implementation{Name: "next-hephaestus", Version: buildinfo.Version}, nil)
	AddTool(server, "list_groups", "List the groups you belong to, each with your role and whether it is your default group", func(ctx context.Context, _ empty) ([]api.GroupMembership, error) {
		return c.Groups(ctx)
	})
	AddTool(server, "set_default_group", "Select one of your groups as the default group for workloads submitted without a group", func(ctx context.Context, in defaultGroupInput) (map[string]string, error) {
		if err := c.SetDefaultGroup(ctx, in.Group); err != nil {
			return nil, err
		}
		return map[string]string{"group": in.Group, "status": "default"}, nil
	})
	AddTool(server, "get_group", "Read a group you administer with its member roster", func(ctx context.Context, in defaultGroupInput) (api.Group, error) {
		return c.GetGroup(ctx, in.Group)
	})
	AddTool(server, "lookup_group_members", "Find active tenants by username in order to add one to a group you administer", func(ctx context.Context, in struct {
		Group string `json:"group" jsonschema:"Group the member will join"`
		Query string `json:"q" jsonschema:"Username text to search for"`
	}) ([]api.GroupMemberCandidate, error) {
		return c.LookupGroupMembers(ctx, in.Group, in.Query)
	})
	AddTool(server, "set_group_member", "Add a member to a group you administer or change their role", func(ctx context.Context, in struct {
		Group  string `json:"group" jsonschema:"Group to change"`
		Tenant string `json:"tenant" jsonschema:"Tenant ID from lookup_group_members"`
		Role   string `json:"role" jsonschema:"admin or member"`
	}) (map[string]string, error) {
		if err := c.SetGroupMember(ctx, in.Group, in.Tenant, in.Role); err != nil {
			return nil, err
		}
		return map[string]string{"group": in.Group, "tenant": in.Tenant, "role": in.Role}, nil
	})
	AddTool(server, "remove_group_member", "Remove a member from a group you administer", func(ctx context.Context, in struct {
		Group  string `json:"group" jsonschema:"Group to change"`
		Tenant string `json:"tenant" jsonschema:"Tenant ID of the member to remove"`
	}) (map[string]string, error) {
		if err := c.RemoveGroupMember(ctx, in.Group, in.Tenant); err != nil {
			return nil, err
		}
		return map[string]string{"group": in.Group, "tenant": in.Tenant, "status": "removed"}, nil
	})
	AddTool(server, "get_quota", "Read a group's Kueue quota and usage", func(ctx context.Context, in groupInput) (api.QuotaResponse, error) { return c.Quota(ctx, in.Group) })
	AddTool(server, "get_billing_summary", "Read a group's billing balance and usage costs", func(ctx context.Context, in groupInput) (api.BillingSummary, error) {
		return c.BillingSummary(ctx, in.Group)
	})
	AddTool(server, "list_events", "List tenant platform events in cursor order", func(ctx context.Context, in eventsInput) ([]api.PlatformEvent, error) {
		return c.Events(ctx, in.After, in.Limit)
	})
	AddTool(server, "list_flavors", "List compute flavors and supported workload kinds", func(ctx context.Context, _ empty) ([]api.FlavorInfo, error) { return c.Flavors(ctx) })
	AddTool(server, "list_images", "List allowed container images", func(ctx context.Context, _ empty) ([]api.ImageInfo, error) { return c.Images(ctx) })
	AddTool(server, "list_datasets", "List datasets available to the current user", func(ctx context.Context, in groupInput) ([]api.DatasetInfo, error) { return c.Datasets(ctx, in.Group) })
	if registerSubmissions == nil {
		AddTool(server, "submit_job", "Submit a Job or Indexed JobSet with explicit Git repository, commit, and optional patch", c.Submit)
		AddTool(server, "submit_workflow", WorkflowDescription, c.SubmitWorkflow)
	} else {
		registerSubmissions(server)
	}
	AddTool(server, "list_jobs", "List jobs with optional history", func(ctx context.Context, in api.JobListOptions) ([]api.JobInfo, error) { return c.Jobs(ctx, in) })
	AddTool(server, "get_job", "Read job, pod, and Kueue admission status", func(ctx context.Context, in jobInstanceInput) (api.JobInfo, error) {
		return c.GetJob(api.WithExpectedJobUID(ctx, in.UID), in.Name)
	})
	AddTool(server, "wait_for_job", "Wait for a job to succeed or fail, up to 300 seconds", func(ctx context.Context, in jobWaitInput) (api.JobInfo, error) {
		if in.TimeoutSeconds < 1 || in.TimeoutSeconds > 300 {
			return api.JobInfo{}, fmt.Errorf("timeout_seconds must be between 1 and 300")
		}
		return c.WaitJob(api.WithExpectedJobUID(ctx, in.UID), in.Name, in.TimeoutSeconds)
	})
	AddTool(server, "get_job_metrics", "Read job metrics", func(ctx context.Context, in jobInput) (api.WorkloadMetrics, error) { return c.JobMetrics(ctx, in.Name) })
	AddTool(server, "whoami", "Read the current user and tenant", func(ctx context.Context, _ empty) (api.UserInfo, error) { return c.WhoAmI(ctx) })
	sdk.AddTool(server, &sdk.Tool{Name: "get_job_logs", Description: "Read recent logs for a job or a specific pod"}, func(ctx context.Context, _ *sdk.CallToolRequest, in logsInput) (*sdk.CallToolResult, any, error) {
		tail := api.DefaultTailLines
		if in.TailLines != nil {
			tail = *in.TailLines
		}
		var out strings.Builder
		ctx = api.WithJobLogGroup(api.WithExpectedJobUID(ctx, in.UID), in.Group)
		if err := c.Logs(ctx, in.Name, in.Pod, tail, false, &logExcerpt{w: &out, remaining: 1 << 20}); err != nil {
			return nil, nil, err
		}
		return textResult(out.String()), nil, nil
	})
	AddTool(server, "cancel_job", "Cancel and delete a job", func(ctx context.Context, in jobInstanceInput) (map[string]string, error) {
		if err := c.Cancel(api.WithExpectedJobUID(ctx, in.UID), in.Name); err != nil {
			return nil, err
		}
		return map[string]string{"name": in.Name, "status": "cancelled"}, nil
	})
	addComputeTools(server, c)
	addVolumeTools(server, c)
	addArtifactTools(server, c)
	addDataTools(server, c)
	return server
}

func AddTool[In, Out any](s *sdk.Server, name, description string, run func(context.Context, In) (Out, error)) {
	sdk.AddTool(s, &sdk.Tool{Name: name, Description: description}, func(ctx context.Context, _ *sdk.CallToolRequest, input In) (*sdk.CallToolResult, any, error) {
		result, err := run(ctx, input)
		if err != nil {
			return nil, nil, err
		}
		data, err := json.Marshal(result)
		if err != nil {
			return nil, nil, err
		}
		return textResult(string(data)), nil, nil
	})
}

func textResult(s string) *sdk.CallToolResult {
	return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: s}}}
}

type logExcerpt struct {
	w         io.Writer
	remaining int
}

func (l *logExcerpt) Write(p []byte) (int, error) {
	if l.remaining == 0 {
		return len(p), nil
	}
	n := min(len(p), l.remaining)
	if _, err := l.w.Write(p[:n]); err != nil {
		return 0, err
	}
	l.remaining -= n
	if l.remaining == 0 {
		_, _ = io.WriteString(l.w, "\n[Log output truncated at 1 MiB]\n")
	}
	return len(p), nil
}
