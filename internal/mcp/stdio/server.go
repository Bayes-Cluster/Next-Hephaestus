package stdio

import (
	"bytes"
	"context"
	"fmt"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/client"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/mcp"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/workspacesync"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"log/slog"
)

type localJobInput struct {
	client.SubmitInput
	UseLocalGitCredential bool `json:"use_local_git_credential,omitempty" jsonschema:"Look up a credential using the local Git helper for this checkout"`
}

func localGitWarning(message string) { slog.Warn(message) }

func NewServer(c *client.Client) *sdk.Server {
	return mcp.NewServer(c, func(server *sdk.Server) {
		mcp.AddTool(server, "sync_devpod", "Upload files from a local directory to a DevPod, respecting Git ignore rules", func(ctx context.Context, in struct {
			Name     string `json:"name"`
			LocalDir string `json:"local_dir"`
			Dest     string `json:"dest,omitempty"`
		}) (map[string]int, error) {
			if in.LocalDir == "" {
				return nil, fmt.Errorf("local_dir is required")
			}
			dest, err := workspacesync.Destination(in.Dest)
			if err != nil {
				return nil, err
			}
			source, err := workspacesync.OpenSource(ctx, in.LocalDir)
			if err != nil {
				return nil, err
			}
			defer source.Close()
			archive, _, count, err := source.Changes(ctx, nil)
			if err != nil {
				return nil, err
			}
			if count > 0 {
				if err := c.SyncDevPod(ctx, in.Name, dest, bytes.NewReader(archive)); err != nil {
					return nil, err
				}
			}
			return map[string]int{"synced": count}, nil
		})
		mcp.AddTool(server, "submit_job", "Submit a Job or Indexed JobSet using the Git checkout in a local directory", func(ctx context.Context, in localJobInput) (api.JobInfo, error) {
			req, err := in.Request(ctx)
			if err != nil {
				return api.JobInfo{}, err
			}
			if in.UseLocalGitCredential {
				ctx = client.WithLocalGitCredential(ctx, in.WorkingDir, req.Git.RepoURL, localGitWarning)
			}
			return c.Submit(ctx, req)
		})
		mcp.AddTool(server, "submit_workflow", mcp.WorkflowDescription, func(ctx context.Context, in struct {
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
				git, err := client.GitContext(ctx, in.WorkingDir, in.IncludeDirtyDiff)
				if err != nil {
					return api.WorkflowInfo{}, err
				}
				req.RepoURL, req.Commit, req.Patch = git.RepoURL, git.CommitSHA, git.Patch
				if in.UseLocalGitCredential {
					ctx = client.WithLocalGitCredential(ctx, in.WorkingDir, req.RepoURL, localGitWarning)
				}
			}
			return c.SubmitWorkflow(ctx, req)
		})
	})
}
