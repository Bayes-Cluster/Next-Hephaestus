package main

import (
	"context"
	"fmt"

	heph "github.com/Bayes-Cluster/Next-Hephaestus/internal/client"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	"github.com/spf13/cobra"
)

type statusSummary struct {
	GroupID         string            `json:"group_id"`
	ActiveDevPods   int               `json:"active_devpods"`
	ActiveJobs      int               `json:"active_jobs"`
	ActiveWorkflows int               `json:"active_workflows"`
	Quota           api.QuotaResponse `json:"quota"`
	BalanceMicros   int64             `json:"balance_micros"`
	Currency        string            `json:"currency"`
}

func statusCommand(client func() (*heph.Client, error)) *cobra.Command {
	return groupCommand(client, "status", "Show active workload counts and group quota and balance",
		func(c *heph.Client, ctx context.Context, group string) (statusSummary, error) {
			billing, err := c.BillingSummary(ctx, group)
			if err != nil {
				return statusSummary{}, fmt.Errorf("query group balance: %w", err)
			}
			if billing.GroupID == "" || (group != "" && billing.GroupID != group) {
				return statusSummary{}, fmt.Errorf("unexpected billing group %q for requested group %q", billing.GroupID, group)
			}
			usage, err := c.Usage(ctx, billing.GroupID)
			if err != nil {
				return statusSummary{}, fmt.Errorf("query workload usage for group %q: %w", billing.GroupID, err)
			}
			return statusSummary{
				GroupID: billing.GroupID, BalanceMicros: billing.BalanceMicros, Currency: billing.Currency,
				ActiveJobs: usage.ActiveJobs, ActiveDevPods: usage.ActiveDevPods,
				ActiveWorkflows: usage.ActiveWorkflows, Quota: usage.Quota,
			}, nil
		})
}
