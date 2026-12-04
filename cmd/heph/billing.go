package main

import (
	"context"

	heph "github.com/Bayes-Cluster/Next-Hephaestus/internal/client"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	"github.com/spf13/cobra"
)

func billingCommand(client func() (*heph.Client, error)) *cobra.Command {
	root := groupCommand(client, "billing", "Show the current balance and usage costs", (*heph.Client).BillingSummary)
	var limit, offset int
	ledger := groupCommand(client, "ledger", "List billing ledger entries", func(c *heph.Client, ctx context.Context, group string) (api.BillingLedger, error) {
		return c.BillingLedger(ctx, group, limit, offset)
	})
	ledger.Flags().IntVar(&limit, "limit", 50, "Maximum entries to return")
	ledger.Flags().IntVar(&offset, "offset", 0, "Entries to skip")
	var from, to string
	usage := groupCommand(client, "usage", "List metered usage", func(c *heph.Client, ctx context.Context, group string) (api.BillingUsage, error) {
		return c.BillingUsage(ctx, group, from, to)
	})
	usage.Flags().StringVar(&from, "from", "", "Start time in RFC3339 (defaults to start of month)")
	usage.Flags().StringVar(&to, "to", "", "End time in RFC3339 (defaults to now)")
	root.AddCommand(ledger, usage)
	return root
}
