package main

import (
	"context"
	"fmt"
	"io"
	"strconv"
	"strings"

	heph "github.com/Bayes-Cluster/Next-Hephaestus/internal/client"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/workspacesync"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

func addDevPodLifecycleCommands(dev *cobra.Command, client func() (*heph.Client, error)) {
	lifecycle := func(use, short string, run func(*heph.Client, context.Context, string) (api.DevPodInfo, error)) *cobra.Command {
		return namedCommand(client, use, short, func(ctx context.Context, c *heph.Client, cmd *cobra.Command, name string) error {
			out, err := run(c, ctx, name)
			if err != nil {
				return err
			}
			return printOutput(cmd, out)
		})
	}
	var showMetrics bool
	get := namedCommand(client, "get", "Inspect a development pod", func(ctx context.Context, c *heph.Client, cmd *cobra.Command, name string) error {
		pod, err := c.GetDevPod(ctx, name)
		if err != nil {
			return err
		}
		if !showMetrics {
			return printOutput(cmd, pod)
		}
		metrics, err := c.DevPodMetrics(ctx, name)
		if err != nil {
			return err
		}
		return printOutput(cmd, devPodDetails{pod, metrics})
	})
	get.Flags().BoolVar(&showMetrics, "show-metrics", false, "include CPU, memory, and GPU telemetry")
	var req api.UpdateDevPodRequest
	var minutes, maxRuntime int
	var portsList string
	update := namedCommand(client, "update", "Update a DevPod's compute flavor, idle policy, runtime limit, or preview ports", func(ctx context.Context, c *heph.Client, cmd *cobra.Command, name string) error {
		flags := cmd.Flags()
		if flags.Changed("flavor") && req.Flavor == "" {
			return fmt.Errorf("--flavor requires a value")
		}
		if flags.Changed("on-idle") && req.OnIdle == "" {
			return fmt.Errorf("--on-idle must be stop, delete, or off")
		}
		input := req
		if flags.Changed("idle-timeout-minutes") {
			input.IdleTimeoutMinutes = &minutes
		}
		if flags.Changed("max-runtime-minutes") {
			input.MaxRuntimeMinutes = &maxRuntime
		}
		if flags.Changed("ports") {
			// An empty value clears the whitelist; anything else is a comma-separated list.
			ports := []int{}
			if portsList != "" {
				for _, part := range strings.Split(portsList, ",") {
					port, err := strconv.Atoi(strings.TrimSpace(part))
					if err != nil {
						return fmt.Errorf("--ports must be comma-separated integers (--ports= clears every port)")
					}
					ports = append(ports, port)
				}
			}
			input.Ports = &ports
		}
		if input.Flavor == "" && input.OnIdle == "" && input.IdleTimeoutMinutes == nil && input.MaxRuntimeMinutes == nil && input.Ports == nil {
			return fmt.Errorf("specify --flavor, --on-idle, --idle-timeout-minutes, --max-runtime-minutes, or --ports")
		}
		out, err := c.UpdateDevPod(ctx, name, input)
		if err != nil {
			return err
		}
		return printOutput(cmd, out)
	})
	update.Flags().StringVar(&req.Flavor, "flavor", "", "new compute flavor")
	update.Flags().StringVar(&req.OnIdle, "on-idle", "", "idle policy (stop, delete, or off)")
	update.Flags().SetNormalizeFunc(normalizeDevPodFlags)
	update.Flags().IntVar(&minutes, "idle-timeout-minutes", 0, "idle timeout in minutes (alias: --idle-timeout, 0 uses the server default)")
	update.Flags().IntVar(&maxRuntime, "max-runtime-minutes", 0, "maximum running time in minutes (alias: --max-runtime, 0 uses the server default, negative turns the limit off)")
	update.Flags().StringVar(&portsList, "ports", "", "preview ports to expose, comma-separated (--ports= clears every port)")
	dev.AddCommand(lifecycle("stop", "Stop a development pod", (*heph.Client).StopDevPod),
		lifecycle("start", "Start a development pod", (*heph.Client).StartDevPod), get, update, devPodExecCommand(client), devPodCopyCommand(client))
}

type devPodDetails struct {
	api.DevPodInfo
	Metrics api.WorkloadMetrics `json:"metrics"`
}

func devPodExecCommand(client func() (*heph.Client, error)) *cobra.Command {
	var input api.DevPodExecRequest
	var interactive, tty, sync bool
	cmd := &cobra.Command{
		Use:   "exec name [flags] -- command [args...]",
		Short: "Run a command in a DevPod",
		Args: func(cmd *cobra.Command, args []string) error {
			if cmd.ArgsLenAtDash() != 1 || len(args) < 2 {
				return fmt.Errorf("expected a DevPod name and a command after --")
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			if interactive || tty {
				for _, flag := range []string{"timeout", "max-output-bytes"} {
					if cmd.Flags().Changed(flag) {
						return fmt.Errorf("--%s is only supported for non-streaming exec", flag)
					}
				}
			}
			dest := ""
			if sync {
				var err error
				// The command runs where the files landed, so --workdir is also the upload destination.
				if dest, err = workspacesync.Destination(input.Workdir); err != nil {
					return err
				}
			}
			c, err := client()
			if err != nil {
				return err
			}
			req := input
			req.Command = args[1:]
			if sync {
				if err := syncDevPodWorkspace(cmd, c, args[0], dest); err != nil {
					return err
				}
				req.Workdir = dest
			}
			if interactive || tty {
				return streamDevPodCommand(cmd, c, args[0], req, interactive, tty)
			}
			out, err := c.ExecDevPod(cmd.Context(), args[0], req)
			if err != nil {
				return err
			}
			if jsonEnabled(cmd) {
				if err := printJSON(cmd.OutOrStdout(), out); err != nil {
					return err
				}
			} else {
				if _, err := io.WriteString(cmd.OutOrStdout(), out.Stdout); err != nil {
					return err
				}
				if _, err := io.WriteString(cmd.ErrOrStderr(), out.Stderr); err != nil {
					return err
				}
				if out.Truncated {
					fmt.Fprintln(cmd.ErrOrStderr(), "DevPod command output truncated")
				}
			}
			if out.TimedOut {
				return fmt.Errorf("DevPod command timed out")
			}
			if out.ExitCode != 0 {
				// A negative capture is a signal with no status to exit by.
				code := max(out.ExitCode, 1)
				return &exitError{code: code, err: fmt.Errorf("DevPod command exited with status %d", out.ExitCode)}
			}
			return nil
		},
	}
	cmd.Flags().BoolVarP(&interactive, "interactive", "i", false, "attach stdin")
	cmd.Flags().BoolVarP(&tty, "tty", "t", false, "allocate a terminal")
	cmd.Flags().StringVarP(&input.Workdir, "workdir", "w", "", "absolute container working directory")
	cmd.Flags().BoolVar(&sync, "sync", false, "upload the current directory to the working directory before the command")
	cmd.Flags().IntVar(&input.TimeoutSeconds, "timeout", api.DefaultDevPodExecTimeoutSeconds, "command timeout in seconds")
	cmd.Flags().IntVar(&input.MaxOutputBytes, "max-output-bytes", api.DefaultDevPodExecOutputBytes, "maximum captured bytes per stream")
	return cmd
}

// checkDevRunFlags rejects the `heph run` flags that describe a Job. A DevPod already fixes its
// flavor, image, storage, and environment, and --dev always streams the command.
func checkDevRunFlags(cmd *cobra.Command) error {
	var rejected []string
	cmd.Flags().Visit(func(flag *pflag.Flag) {
		switch flag.Name {
		case "dev", "profile", "profile-file", "server":
		default:
			rejected = append(rejected, "--"+flag.Name)
		}
	})
	if len(rejected) > 0 {
		return fmt.Errorf("%s cannot be combined with --dev", strings.Join(rejected, ", "))
	}
	return nil
}

// runInDevPod uploads the current directory to a DevPod's workspace and streams a command there
// until it ends, which `heph run --dev` does instead of submitting a Job.
func runInDevPod(cmd *cobra.Command, c *heph.Client, name string, command []string) error {
	const dest = "/workspace"
	if err := syncDevPodWorkspace(cmd, c, name, dest); err != nil {
		return err
	}
	return streamDevPodCommand(cmd, c, name, api.DevPodExecRequest{Command: command, Workdir: dest}, false, false)
}
