package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"strings"

	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

type SubmitInput struct {
	api.WorkloadStorage
	WorkingDir       string            `json:"working_dir" jsonschema:"Local Git working directory"`
	Flavor           string            `json:"flavor"`
	Image            string            `json:"image"`
	Command          []string          `json:"command"`
	Kind             string            `json:"kind,omitempty" jsonschema:"Workload kind: job or jobset"`
	Replicas         *int32            `json:"replicas,omitempty" jsonschema:"Number of indexed JobSet pods (minimum 1, default 1)"`
	Datasets         []string          `json:"datasets,omitempty"`
	IncludeDirtyDiff bool              `json:"include_dirty_diff,omitempty"`
	Name             string            `json:"name,omitempty"`
	Env              map[string]string `json:"env,omitempty"`
}

type localJobInput struct {
	SubmitInput
	UseLocalGitCredential bool `json:"use_local_git_credential,omitempty" jsonschema:"Look up a credential using the local Git helper for this checkout"`
}

func localGitWarning(message string) { slog.Warn(message) }

func (s SubmitInput) Request(ctx context.Context) (api.SubmitJobRequest, error) {
	if s.WorkingDir == "" || len(s.Command) == 0 {
		return api.SubmitJobRequest{}, fmt.Errorf("working_dir and command are required")
	}
	git, err := GitContext(ctx, s.WorkingDir, s.IncludeDirtyDiff)
	if err != nil {
		return api.SubmitJobRequest{}, err
	}
	kind := s.Kind
	if kind == "" {
		kind = api.KindJob
	}
	req := api.SubmitJobRequest{Name: s.Name, Kind: kind, Flavor: s.Flavor, Image: s.Image, Command: s.Command, Env: s.Env, Datasets: s.Datasets, Git: git,
		WorkloadStorage: s.WorkloadStorage, Replicas: s.Replicas}
	return req, nil
}

type empty struct{}
type jobInput struct {
	Name string `json:"name"`
}
type listInput struct {
	Limit int `json:"limit,omitempty"`
}
type eventsInput struct {
	After int64 `json:"after,omitempty" jsonschema:"Return events with IDs greater than this cursor"`
	Limit int   `json:"limit,omitempty"`
}
type logsInput struct {
	Name      string `json:"name"`
	Pod       string `json:"pod,omitempty"`
	TailLines *int   `json:"tail_lines,omitempty"`
}

func NewServer(c *Client) *sdk.Server {
	return newServer(c, true)
}

func newServer(c *Client, localGit bool) *sdk.Server {
	server := sdk.NewServer(&sdk.Implementation{Name: "next-hephaestus", Version: "0.1.0"}, nil)
	addTool(server, "get_quota", "Read the tenant's Kueue quota and usage", func(ctx context.Context, _ empty) (api.QuotaResponse, error) { return c.Quota(ctx) })
	addTool(server, "get_billing_summary", "Read the tenant's billing balance and usage costs", func(ctx context.Context, _ empty) (api.BillingSummary, error) { return c.BillingSummary(ctx) })
	addTool(server, "list_events", "List tenant platform events in cursor order", func(ctx context.Context, in eventsInput) ([]api.PlatformEvent, error) {
		return c.Events(ctx, in.After, in.Limit)
	})
	addTool(server, "list_flavors", "List compute flavors and supported workload kinds", func(ctx context.Context, _ empty) ([]api.FlavorInfo, error) { return c.Flavors(ctx) })
	addTool(server, "list_images", "List allowed container images", func(ctx context.Context, _ empty) ([]api.ImageInfo, error) { return c.Images(ctx) })
	addTool(server, "list_datasets", "List datasets available to the current user", func(ctx context.Context, _ empty) ([]api.DatasetInfo, error) { return c.Datasets(ctx) })
	if localGit {
		addTool(server, "submit_job", "Submit a Job or Indexed JobSet using the Git checkout in a local directory", func(ctx context.Context, in localJobInput) (api.JobInfo, error) {
			req, err := in.Request(ctx)
			if err != nil {
				return api.JobInfo{}, err
			}
			if in.UseLocalGitCredential {
				ctx = WithLocalGitCredential(ctx, in.WorkingDir, req.Git.RepoURL, localGitWarning)
			}
			return c.Submit(ctx, req)
		})
	} else {
		addTool(server, "submit_job", "Submit a Job or Indexed JobSet with explicit Git repository, commit, and optional patch", c.Submit)
	}
	addTool(server, "list_jobs", "List jobs and their current states", func(ctx context.Context, in listInput) ([]api.JobInfo, error) { return c.Jobs(ctx, in.Limit) })
	addTool(server, "get_job", "Read job, pod, and Kueue admission status", func(ctx context.Context, in jobInput) (api.JobInfo, error) { return c.GetJob(ctx, in.Name) })
	addTool(server, "get_job_metrics", "Read job metrics", func(ctx context.Context, in jobInput) (api.WorkloadMetrics, error) { return c.JobMetrics(ctx, in.Name) })
	addTool(server, "whoami", "Read the current user and tenant", func(ctx context.Context, _ empty) (api.UserInfo, error) { return c.WhoAmI(ctx) })
	sdk.AddTool(server, &sdk.Tool{Name: "get_job_logs", Description: "Read recent logs for a job or a specific pod"}, func(ctx context.Context, _ *sdk.CallToolRequest, in logsInput) (*sdk.CallToolResult, any, error) {
		tail := api.DefaultTailLines
		if in.TailLines != nil {
			tail = *in.TailLines
		}
		var out strings.Builder
		if err := c.Logs(ctx, in.Name, in.Pod, tail, false, &logExcerpt{w: &out, remaining: 1 << 20}); err != nil {
			return nil, nil, err
		}
		return textResult(out.String()), nil, nil
	})
	addTool(server, "cancel_job", "Cancel and delete a job", func(ctx context.Context, in jobInput) (map[string]string, error) {
		if err := c.Cancel(ctx, in.Name); err != nil {
			return nil, err
		}
		return map[string]string{"name": in.Name, "status": "cancelled"}, nil
	})
	addPhaseTools(server, c, localGit)
	addVolumeTools(server, c)
	addArtifactTools(server, c)
	addDataTools(server, c)
	return server
}

func addTool[In, Out any](s *sdk.Server, name, description string, run func(context.Context, In) (Out, error)) {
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
