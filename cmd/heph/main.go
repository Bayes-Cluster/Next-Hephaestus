package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/auth"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/buildinfo"
	heph "github.com/Bayes-Cluster/Next-Hephaestus/internal/client"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/mcp/stdio"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/spf13/cobra"
	"golang.org/x/sync/semaphore"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	root := newRoot()
	if err := root.ExecuteContext(ctx); err != nil {
		os.Exit(reportError(root, err))
	}
}

// reportError prints a failed command's error the way --json asks and returns the exit status.
func reportError(root *cobra.Command, err error) int {
	code := exitCodeOf(err)
	if on, flagErr := root.PersistentFlags().GetBool("json"); flagErr == nil && on {
		_ = printJSON(root.ErrOrStderr(), map[string]any{"error": errorMessage(err)})
	} else {
		fmt.Fprintln(root.ErrOrStderr(), err)
	}
	return code
}

// errorMessage carries an api.Error's code next to its message when the failure has one.
func errorMessage(err error) map[string]string {
	var detail api.Error
	if errors.As(err, &detail) {
		return map[string]string{"code": detail.Code, "message": detail.Message}
	}
	return map[string]string{"message": err.Error()}
}

// exitError ends the CLI with a specific status after main prints its message.
type exitError struct {
	code int
	err  error
}

func (e *exitError) Error() string { return e.err.Error() }
func (e *exitError) Unwrap() error { return e.err }

func exitCodeOf(err error) int {
	var typed *exitError
	if errors.As(err, &typed) {
		// A negative code is a signal, which has no meaningful status to exit with.
		if typed.code < 1 {
			return 1
		}
		return min(typed.code, 255)
	}
	return 1
}

func submissionGitContext(cmd *cobra.Command, dir, repo string) context.Context {
	if os.Getenv("HEPH_TOKEN") != "" && os.Getenv("HEPH_GIT_TOKEN") != "" {
		return cmd.Context()
	}
	return heph.WithLocalGitCredential(cmd.Context(), dir, repo, func(message string) {
		fmt.Fprintln(cmd.ErrOrStderr(), message)
	})
}

func newRoot() *cobra.Command {
	root := &cobra.Command{Use: "heph", Short: "Submit and manage Next-Hephaestus workloads", Version: buildinfo.Version, SilenceUsage: true, SilenceErrors: true}
	// Sub-commands with their own persistent pre-run hook keep the root's progress hook too.
	cobra.EnableTraverseRunHooks = true
	root.SetVersionTemplate("{{.Version}}\n")
	root.AddCommand(&cobra.Command{
		Use:   "version",
		Short: "Print the heph version",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if jsonEnabled(cmd) {
				return printJSON(cmd.OutOrStdout(), map[string]string{"version": cmd.Root().Version})
			}
			_, err := fmt.Fprintln(cmd.OutOrStdout(), cmd.Root().Version)
			return err
		},
	})
	root.PersistentFlags().Bool("json", false, "output JSON instead of formatted tables/cards")
	server := root.PersistentFlags().String("server", "", "Next-Hephaestus server URL (or HEPH_SERVER)")
	root.PersistentPreRun = func(cmd *cobra.Command, _ []string) {
		cmd.SetContext(withProgress(cmd))
	}
	credentialLock := semaphore.NewWeighted(1)
	serverOverride := func() string {
		if root.PersistentFlags().Changed("server") {
			return *server
		}
		return os.Getenv("HEPH_SERVER")
	}
	clientFor := func(base string) (*heph.Client, error) {
		path, err := auth.CredentialsPath()
		if err != nil {
			return nil, err
		}
		base, err = normalizeServer(base)
		if err != nil {
			return nil, err
		}
		return heph.NewClient(base, func(ctx context.Context) (string, string, error) {
			if err := credentialLock.Acquire(ctx, 1); err != nil {
				return "", "", err
			}
			defer credentialLock.Release(1)
			creds, err := auth.LoadCredentials(path)
			if errors.Is(err, os.ErrNotExist) {
				return "", "", errors.New("run heph login first")
			}
			if err != nil {
				return "", "", err
			}
			if saved, err := normalizeServer(creds.Server); err != nil || base != saved {
				return "", "", errors.New("run heph login for this server")
			}
			changed, err := creds.Refresh(ctx)
			if err != nil {
				return "", "", err
			}
			if changed {
				if err := creds.Save(path); err != nil {
					return "", "", err
				}
			}
			return creds.IDToken, creds.Token.AccessToken, nil
		})
	}

	client := func() (*heph.Client, error) {
		base := serverOverride()
		if token := os.Getenv("HEPH_TOKEN"); token != "" {
			if strings.TrimSpace(base) == "" {
				return nil, errors.New("HEPH_TOKEN requires HEPH_SERVER or --server")
			}
			base, err := normalizeServer(base)
			if err != nil {
				return nil, err
			}
			scheme, _, _ := strings.Cut(base, "://")
			if !strings.EqualFold(scheme, "https") {
				return nil, errors.New("HEPH_TOKEN requires an HTTPS server URL")
			}
			gitToken := os.Getenv("HEPH_GIT_TOKEN")
			return heph.NewClient(base, func(context.Context) (string, string, error) {
				return token, gitToken, nil
			})
		}
		if base == "" {
			var err error
			base, err = savedServer()
			if err != nil {
				return nil, err
			}
			if base == "" {
				base = "http://127.0.0.1:8080"
			}
		}
		return clientFor(base)
	}
	root.AddCommand(loginCommand(serverOverride, clientFor), logoutCommand(), configCommand(), skillsCommand(), groupsCommand(client))
	root.AddCommand(tokenCommand(client))
	root.AddCommand(gitCredentialCommand(client))
	root.AddCommand(doctorCommand(client))
	var jobOptions api.JobListOptions
	ps := jsonCommand(client, "ps", "List jobs", func(c *heph.Client, ctx context.Context) ([]api.JobInfo, error) {
		if jobOptions.Limit < 0 {
			return nil, fmt.Errorf("--limit must be non-negative")
		}
		return c.Jobs(ctx, jobOptions)
	})
	ps.Flags().IntVar(&jobOptions.Limit, "limit", 0, "maximum number of matching jobs")
	ps.Flags().StringVar(&jobOptions.Status, "status", "", "filter by job status")
	ps.Flags().BoolVar(&jobOptions.History, "history", false, "include historical jobs")
	ps.Flags().StringVar(&jobOptions.After, "after", "", "continue after a job history cursor")
	ps.Flags().StringVar(&jobOptions.Group, "group", "", "filter job history by group")
	var jobMetrics bool
	var getUID string
	get := namedCommand(client, "get", "Inspect a job", func(ctx context.Context, c *heph.Client, cmd *cobra.Command, name string) error {
		ctx = api.WithExpectedJobUID(ctx, getUID)
		if jobMetrics {
			result, err := c.JobMetrics(ctx, name)
			if err != nil {
				return err
			}
			return printOutput(cmd, result)
		}
		result, err := c.GetJob(ctx, name)
		if err != nil {
			return err
		}
		return printOutput(cmd, result)
	})
	get.Flags().BoolVar(&jobMetrics, "metrics", false, "show job metrics")
	get.Flags().StringVar(&getUID, "uid", "", "require this live job UID")
	root.AddCommand(
		jsonCommand(client, "whoami", "Show the current user and tenant", (*heph.Client).WhoAmI),
		jsonCommand(client, "flavors", "List compute flavors", (*heph.Client).Flavors),
		jsonCommand(client, "images", "List allowed container images", (*heph.Client).Images),
		groupCommand(client, "datasets", "List available datasets", (*heph.Client).Datasets),
		groupCommand(client, "quota", "Show queue quota and usage", (*heph.Client).Quota),
		groupCommand(client, "usage", "Show active workloads and group quota", (*heph.Client).Usage),
		statusCommand(client),
		billingCommand(client),
		eventsCommand(client),
		devCommand(client),
		syncCommand(client),
		workflowCommand(client),
		volumeCommand(client),
		artifactCommand(client),
		dataCommand(client),
		secretCommand(client),
		ps, get, metricsCommand(client),
	)
	root.AddCommand(waitCommand(client))
	input := heph.SubmitInput{}
	var applyStorage func(*api.WorkloadStorage) error
	var readProfile func() (launchProfile, error)
	var replicas int32
	var timeout int64
	var retries int32
	var wait, followRun bool
	var waitTimeout time.Duration
	var devPod string
	run := &cobra.Command{Use: "run [flags] [-- command [args...]]", Aliases: []string{"job"}, Short: "Submit the current Git checkout as a job", RunE: func(cmd *cobra.Command, args []string) error {
		if cmd.Flags().Changed("dev") && devPod == "" {
			return fmt.Errorf("specify a non-empty --dev DevPod name")
		}
		if devPod != "" {
			if err := checkDevRunFlags(cmd); err != nil {
				return err
			}
		}
		if waitTimeout < 0 || (cmd.Flags().Changed("wait-timeout") && !wait && !followRun) {
			return fmt.Errorf("--wait-timeout must be non-negative and requires --wait or --follow")
		}
		reqInput := input
		profile, err := readProfile()
		if err != nil {
			return err
		}
		reqInput.Command, err = profile.runCommand(args)
		if err != nil {
			return err
		}
		c, err := client()
		if err != nil {
			return err
		}
		if devPod != "" {
			return runInDevPod(cmd, c, devPod, reqInput.Command)
		}
		profile.apply(cmd, &reqInput.Flavor, &reqInput.Image, &reqInput.Group, &reqInput.Env, &reqInput.WorkloadStorage)
		if err := applyUserDefaults(cmd, &reqInput.Flavor, &reqInput.Image); err != nil {
			return err
		}
		if reqInput.Group, err = resolveGroup(cmd, reqInput.Group); err != nil {
			return err
		}
		if err := applyStorage(&reqInput.WorkloadStorage); err != nil {
			return err
		}
		if reqInput.WorkingDir == "" {
			reqInput.WorkingDir = "."
		}
		reqInput.WorkingDir, err = filepath.Abs(reqInput.WorkingDir)
		if err != nil {
			return err
		}
		if cmd.Flags().Changed("replicas") {
			reqInput.Replicas = &replicas
		} else if profile.Replicas != nil {
			reqInput.Replicas = profile.Replicas
		}
		reqInput.ActiveDeadlineSeconds, reqInput.BackoffLimit = profile.ActiveDeadlineSeconds, profile.BackoffLimit
		if cmd.Flags().Changed("timeout") {
			reqInput.ActiveDeadlineSeconds = &timeout
		}
		if cmd.Flags().Changed("retries") {
			reqInput.BackoffLimit = &retries
		}
		if !cmd.Flags().Changed("dataset") && len(profile.Datasets) > 0 {
			reqInput.Datasets = profile.Datasets
		}
		if !cmd.Flags().Changed("dirty") && profile.Dirty != nil {
			reqInput.IncludeDirtyDiff = *profile.Dirty
		}
		req, err := reqInput.Request(cmd.Context())
		if err != nil {
			return err
		}
		ctx := submissionGitContext(cmd, reqInput.WorkingDir, req.Git.RepoURL)
		result, err := c.Submit(ctx, req)
		if err != nil {
			return err
		}
		if !wait && !followRun {
			return printOutput(cmd, result)
		}
		ctx = api.WithExpectedJobUID(ctx, result.UID)
		if followRun {
			if waitTimeout > 0 {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, waitTimeout)
				defer cancel()
			}
			ctx = api.WithJobLogGroup(ctx, result.Group)
			result, err = followJob(ctx, c, result.Name, cmd.OutOrStdout(), cmd.ErrOrStderr())
			if err != nil {
				return err
			}
			if result.Status == "Failed" {
				return fmt.Errorf("job %q failed", result.Name)
			}
			return nil
		}
		// --wait reports like `heph wait`: a timeout prints the latest state and exits 124.
		return waitJobRun(cmd, c, result.Name, result.UID, waitTimeout)
	}}
	flags := run.Flags()
	flags.BoolVar(&wait, "wait", false, "wait for the job to finish")
	flags.BoolVarP(&followRun, "follow", "f", false, "stream job logs and wait for the job to finish")
	flags.DurationVar(&waitTimeout, "wait-timeout", 0, "maximum time to wait after submission (0 means unlimited)")
	flags.StringVar(&input.Name, "name", "", "job name")
	flags.StringVar(&input.Flavor, "flavor", "", "compute flavor")
	flags.StringVar(&input.Image, "image", "", "workload image")
	flags.StringVar(&input.Group, "group", "", "group to charge and queue under (default: heph.yaml, default_group, then your default group on the server)")
	flags.Int32Var(&replicas, "replicas", 1, "number of replicas")
	flags.Int64Var(&timeout, "timeout", 0, "Job runtime limit in seconds after admission")
	flags.Int32Var(&retries, "retries", 0, "Job retry limit (0 to 5)")
	flags.StringArrayVar(&input.Datasets, "dataset", nil, "dataset to mount (repeatable)")
	flags.StringToStringVar(&input.Env, "env", nil, "environment variables as KEY=VALUE")
	flags.BoolVar(&input.IncludeDirtyDiff, "dirty", false, "include tracked staged and unstaged changes")
	flags.StringVar(&devPod, "dev", "", "sync the current directory to this DevPod and run the command there instead of submitting a job")
	flags.StringVar(&input.WorkingDir, "working-dir", "", "local Git working directory")
	applyStorage = workloadStorageFlags(run)
	readProfile = profileFlags(run)
	root.AddCommand(run)
	var follow bool
	var pod string
	var tail int
	var logsUID string
	var logsGroup string
	logs := &cobra.Command{Use: "logs job-name", Short: "Read job logs", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		c, err := client()
		if err != nil {
			return err
		}
		ctx := api.WithJobLogGroup(api.WithExpectedJobUID(cmd.Context(), logsUID), logsGroup)
		err = c.Logs(ctx, args[0], pod, tail, follow, cmd.OutOrStdout())
		if errors.Is(err, context.Canceled) {
			return nil
		}
		return err
	}}
	logs.Flags().BoolVarP(&follow, "follow", "f", false, "follow logs as they arrive")
	logs.Flags().StringVar(&pod, "pod", "", "specific job pod")
	logs.Flags().IntVar(&tail, "tail", api.DefaultTailLines, "number of lines to read per pod")
	logs.Flags().StringVar(&logsUID, "uid", "", "require this live job UID")
	logs.Flags().StringVar(&logsGroup, "group", "", "group to read logs from")
	root.AddCommand(logs)
	var cancelUID string
	cancelJob := &cobra.Command{Use: "cancel job-name", Short: "Cancel a job", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		c, err := client()
		if err != nil {
			return err
		}
		if err := c.Cancel(api.WithExpectedJobUID(cmd.Context(), cancelUID), args[0]); err != nil {
			return err
		}
		return printStatus(cmd, args[0], map[string]string{"name": args[0], "status": "cancelled"})
	}}
	cancelJob.Flags().StringVar(&cancelUID, "uid", "", "require this live job UID")
	root.AddCommand(cancelJob)
	root.AddCommand(&cobra.Command{Use: "mcp", Short: "Serve Next-Hephaestus tools over stdio MCP", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		c, err := client()
		if err != nil {
			return err
		}
		err = stdio.Run(cmd.Context(), c, &sdk.StdioTransport{})
		if errors.Is(err, context.Canceled) {
			return nil
		}
		return err
	}})
	groupCommands(root)
	return root
}

func groupCommands(root *cobra.Command) {
	for _, group := range []struct{ id, title, commands string }{
		{"core", "CORE WORKLOADS", "run ps get logs wait metrics cancel flavors images datasets"},
		{"dev", "INTERACTIVE DEV", "dev sync"},
		{"storage", "STORAGE & DATA", "artifact volume data"},
		{"pipelines", "PIPELINES & SECRETS", "workflow secret"},
		{"account", "AGENT & ACCOUNT", "mcp skills whoami login logout group billing quota usage events doctor"},
		{"config", "CONFIGURATION", "config"},
	} {
		root.AddGroup(&cobra.Group{ID: group.id, Title: group.title})
		for _, cmd := range root.Commands() {
			if strings.Contains(" "+group.commands+" ", " "+cmd.Name()+" ") {
				cmd.GroupID = group.id
			}
		}
	}
	root.Example = "  heph login https://heph.example.com\n  heph run -- python train.py\n  heph dev create studio --on-idle stop\n  heph skills install -a codex"
	root.SetUsageTemplate(strings.Replace(root.UsageTemplate(), "Examples:", "EXAMPLES", 1))
}

func jsonCommand[T any](client func() (*heph.Client, error), use, short string, call func(*heph.Client, context.Context) (T, error)) *cobra.Command {
	return &cobra.Command{Use: use, Short: short, Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		c, err := client()
		if err != nil {
			return err
		}
		value, err := call(c, cmd.Context())
		if err != nil {
			return err
		}
		return printOutput(cmd, value)
	}}
}

func printJSON(w io.Writer, value any) error {
	encoder := json.NewEncoder(w)
	encoder.SetIndent("", "  ")
	return encoder.Encode(value)
}

func openBrowser(address string) {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", address)
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", address)
	default:
		cmd = exec.Command("xdg-open", address)
	}
	if err := cmd.Start(); err == nil {
		go func() { _ = cmd.Wait() }()
	}
}
