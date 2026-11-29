package main

import (
	"encoding/json"
	"fmt"
	"text/tabwriter"

	heph "github.com/Bayes-Cluster/Next-Hephaestus/internal/mcp"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	"github.com/spf13/cobra"
)

func eventsCommand(client func() (*heph.Client, error)) *cobra.Command {
	var after int64
	var follow, asJSON bool
	cmd := &cobra.Command{Use: "events", Short: "Read tenant platform events", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		if after < 0 {
			return fmt.Errorf("--after must be non-negative")
		}
		c, err := client()
		if err != nil {
			return err
		}
		ctx, out := cmd.Context(), cmd.OutOrStdout()
		encoder := json.NewEncoder(out)
		if follow {
			err := c.FollowEvents(ctx, after, func(event api.PlatformEvent) error {
				if asJSON {
					return encoder.Encode(event)
				}
				_, err := fmt.Fprintf(out, "%d  %s  %s\n", event.ID, event.Kind, event.Message)
				return err
			})
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		events, err := c.Events(ctx, after, 0)
		if err != nil {
			return err
		}
		if asJSON {
			return encoder.Encode(events)
		}
		table := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
		fmt.Fprintln(table, "ID\tEVENT\tMESSAGE")
		for _, event := range events {
			fmt.Fprintf(table, "%d\t%s\t%s\n", event.ID, event.Kind, event.Message)
		}
		return table.Flush()
	}}
	cmd.Flags().Int64Var(&after, "after", 0, "read events with IDs greater than this cursor")
	cmd.Flags().BoolVarP(&follow, "follow", "f", false, "stream events as they arrive")
	cmd.Flags().BoolVar(&asJSON, "json", false, "print JSON (one object per line with --follow)")
	return cmd
}
