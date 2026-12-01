package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	heph "github.com/Bayes-Cluster/Next-Hephaestus/internal/client"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	"github.com/spf13/cobra"
)

func eventsCommand(client func() (*heph.Client, error)) *cobra.Command {
	var after int64
	var follow bool
	var limit int
	cmd := &cobra.Command{Use: "events", Short: "Read tenant platform events", Long: "Read tenant platform events. With --follow --json, each event is written as one JSON object per line.", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		if after < 0 {
			return fmt.Errorf("--after must be non-negative")
		}
		if limit < 0 || follow && cmd.Flags().Changed("limit") {
			return fmt.Errorf("--limit requires a non-negative value and cannot be used with --follow")
		}
		c, err := client()
		if err != nil {
			return err
		}
		ctx, out := cmd.Context(), cmd.OutOrStdout()
		encoder := json.NewEncoder(out)
		if follow {
			err := c.FollowEvents(ctx, after, func(event api.PlatformEvent) error {
				if jsonEnabled(cmd) {
					return encoder.Encode(event)
				}
				renderer := newTerminalRenderer(out, time.Now())
				row := renderer.eventRow(event)
				for i := range row {
					row[i] = terminalText(row[i])
				}
				_, err := fmt.Fprintln(out, strings.Join(row, "  "))
				return err
			})
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		events, err := c.Events(ctx, after, limit)
		if err != nil {
			return err
		}
		return printOutput(cmd, events)
	}}
	cmd.Flags().Int64Var(&after, "after", 0, "read events with IDs greater than this cursor")
	cmd.Flags().IntVar(&limit, "limit", 0, "maximum number of events")
	cmd.Flags().BoolVarP(&follow, "follow", "f", false, "stream events as they arrive")
	return cmd
}
