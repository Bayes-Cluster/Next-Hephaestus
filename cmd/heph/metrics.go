package main

import (
	"context"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/client"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/storage"
	"github.com/spf13/cobra"
)

// metricsCommand reads a job's collected training metric curves by UID, following the server's
// pagination until every point is fetched.
func metricsCommand(client func() (*client.Client, error)) *cobra.Command {
	var group string
	cmd := &cobra.Command{
		Use:   "metrics <uid>",
		Short: "Show a job's training metric curves",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			page, err := allMetrics(cmd.Context(), c, args[0], group)
			if err != nil {
				return err
			}
			return printOutput(cmd, page)
		},
	}
	cmd.Flags().StringVar(&group, "group", "", "group the job ran in")
	return cmd
}

// allMetrics fetches one page after another and merges them into a single result. The
// collection status comes from the last page, and an empty result stays an empty list.
func allMetrics(ctx context.Context, c *client.Client, uid, group string) (storage.MetricsPage, error) {
	var page storage.MetricsPage
	for {
		next, err := c.JobHistoryMetrics(ctx, uid, group, 0, page.Next)
		if err != nil {
			return page, err
		}
		page.Points = append(page.Points, next.Points...)
		page.Collection = next.Collection
		if next.Next == "" {
			page.Next = ""
			if page.Points == nil {
				page.Points = []storage.TFScalar{}
			}
			return page, nil
		}
		page.Next = next.Next
	}
}
