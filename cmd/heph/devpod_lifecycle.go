package main

import (
	"context"
	"fmt"
	"io"

	heph "github.com/Bayes-Cluster/Next-Hephaestus/internal/client"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	"github.com/spf13/cobra"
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
	var flavor string
	resize := lifecycle("resize", "Change a DevPod's compute flavor", func(c *heph.Client, ctx context.Context, name string) (api.DevPodInfo, error) {
		return c.ResizeDevPod(ctx, name, flavor)
	})
	resize.Flags().StringVar(&flavor, "flavor", "", "new compute flavor")
	_ = resize.MarkFlagRequired("flavor")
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
	update := namedCommand(client, "update", "Update a DevPod's compute flavor, idle policy, or runtime limit", func(ctx context.Context, c *heph.Client, cmd *cobra.Command, name string) error {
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
		if input.Flavor == "" && input.OnIdle == "" && input.IdleTimeoutMinutes == nil && input.MaxRuntimeMinutes == nil {
			return fmt.Errorf("specify --flavor, --on-idle, --idle-timeout-minutes, or --max-runtime-minutes")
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
	update.Flags().IntVar(&maxRuntime, "max-runtime-minutes", 0, "maximum running time in minutes (alias: --max-runtime, 0 uses the server default)")
	dev.AddCommand(lifecycle("stop", "Stop a development pod", (*heph.Client).StopDevPod),
		lifecycle("start", "Start a development pod", (*heph.Client).StartDevPod), resize, get, update, devPodExecCommand(client), devPodCopyCommand(client))
}

type devPodDetails struct {
	api.DevPodInfo
	Metrics api.WorkloadMetrics `json:"metrics"`
}

func devPodExecCommand(client func() (*heph.Client, error)) *cobra.Command {
	var input api.DevPodExecRequest
	var interactive, tty bool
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
			c, err := client()
			if err != nil {
				return err
			}
			req := input
			req.Command = args[1:]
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
				return fmt.Errorf("DevPod command exited with status %d", out.ExitCode)
			}
			return nil
		},
	}
	cmd.Flags().BoolVarP(&interactive, "interactive", "i", false, "attach stdin")
	cmd.Flags().BoolVarP(&tty, "tty", "t", false, "allocate a terminal")
	cmd.Flags().StringVarP(&input.Workdir, "workdir", "w", "", "absolute container working directory")
	cmd.Flags().IntVar(&input.TimeoutSeconds, "timeout", api.DefaultDevPodExecTimeoutSeconds, "command timeout in seconds")
	cmd.Flags().IntVar(&input.MaxOutputBytes, "max-output-bytes", api.DefaultDevPodExecOutputBytes, "maximum captured bytes per stream")
	return cmd
}
