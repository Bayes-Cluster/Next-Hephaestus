package main

import (
	"context"
	"errors"
	"fmt"
	"time"

	heph "github.com/Bayes-Cluster/Next-Hephaestus/internal/client"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	"github.com/spf13/cobra"
)

// waitTimedOut is the exit status when --wait-timeout passed with the workload not terminal.
const waitTimedOut = 124

// waitJobRun waits for a job, prints the latest state, and maps a local timeout to exit 124
// and a failed job to exit 1, the way `heph run --wait` reports a failed job. A uid pins the
// run: a same-name rebuild answers CONFLICT instead of silently following the new one.
func waitJobRun(cmd *cobra.Command, c *heph.Client, name, uid string, timeout time.Duration) error {
	ctx := cmd.Context()
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	ctx = api.WithExpectedJobUID(ctx, uid)
	job, err := c.WaitJob(ctx, name, 0)
	if err != nil && !errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	if err := printOutput(cmd, job); err != nil {
		return err
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return &exitError{code: waitTimedOut, err: fmt.Errorf("wait timed out for job %q", name)}
	}
	if job.Status == "Failed" {
		return fmt.Errorf("job %q failed", name)
	}
	return nil
}

func waitCommand(client func() (*heph.Client, error)) *cobra.Command {
	var waitTimeout time.Duration
	var uid string
	wait := &cobra.Command{
		Use: "wait name", Short: "Wait for a job to finish", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if waitTimeout < 0 {
				return fmt.Errorf("--wait-timeout must be non-negative")
			}
			c, err := client()
			if err != nil {
				return err
			}
			return waitJobRun(cmd, c, args[0], uid, waitTimeout)
		},
	}
	wait.Flags().DurationVar(&waitTimeout, "wait-timeout", 0, "maximum time to wait (0 means unlimited)")
	wait.Flags().StringVar(&uid, "uid", "", "require this live job UID")
	return wait
}
