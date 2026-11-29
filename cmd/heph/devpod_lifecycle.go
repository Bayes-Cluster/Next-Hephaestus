package main

import (
	"context"
	"fmt"
	"io"

	heph "github.com/Bayes-Cluster/Next-Hephaestus/internal/mcp"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	"github.com/spf13/cobra"
)

func addDevPodLifecycleCommands(dev *cobra.Command, client func() (*heph.Client, error)) {
	lifecycle := func(use, short string, run func(*heph.Client, context.Context, string) (api.DevPodInfo, error)) *cobra.Command {
		var jsonOutput bool
		cmd := namedCommand(client, use, short, func(ctx context.Context, c *heph.Client, cmd *cobra.Command, name string) error {
			out, err := run(c, ctx, name)
			if err != nil {
				return err
			}
			if jsonOutput {
				return printJSON(cmd.OutOrStdout(), out)
			}
			status := out.Status
			if out.StopReason != "" {
				status += " (" + out.StopReason + ")"
			}
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "%s: %s [%s]\n", out.Name, status, out.Flavor)
			return err
		})
		cmd.Flags().BoolVar(&jsonOutput, "json", false, "output JSON")
		return cmd
	}
	var flavor string
	resize := lifecycle("resize", "Change a DevPod's compute flavor", func(c *heph.Client, ctx context.Context, name string) (api.DevPodInfo, error) {
		return c.ResizeDevPod(ctx, name, flavor)
	})
	resize.Flags().StringVar(&flavor, "flavor", "", "new compute flavor")
	_ = resize.MarkFlagRequired("flavor")
	dev.AddCommand(lifecycle("stop", "Stop a development pod", (*heph.Client).StopDevPod),
		lifecycle("start", "Start a development pod", (*heph.Client).StartDevPod), resize, devPodExecCommand(client))
}

func devPodExecCommand(client func() (*heph.Client, error)) *cobra.Command {
	var input api.DevPodExecRequest
	var jsonOutput bool
	cmd := &cobra.Command{
		Use:   "exec name [flags] -- command [args...]",
		Short: "Run a non-interactive command in a DevPod",
		Args: func(cmd *cobra.Command, args []string) error {
			if cmd.ArgsLenAtDash() != 1 || len(args) < 2 {
				return fmt.Errorf("expected a DevPod name and a command after --")
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			req := input
			req.Command = args[1:]
			out, err := c.ExecDevPod(cmd.Context(), args[0], req)
			if err != nil {
				return err
			}
			if jsonOutput {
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
	cmd.Flags().StringVar(&input.Workdir, "workdir", "", "absolute container working directory")
	cmd.Flags().IntVar(&input.TimeoutSeconds, "timeout", api.DefaultDevPodExecTimeoutSeconds, "command timeout in seconds")
	cmd.Flags().IntVar(&input.MaxOutputBytes, "max-output-bytes", api.DefaultDevPodExecOutputBytes, "maximum captured bytes per stream")
	cmd.Flags().BoolVar(&jsonOutput, "json", false, "output JSON")
	return cmd
}
