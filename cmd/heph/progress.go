package main

import (
	"context"
	"fmt"
	"strings"
	"time"

	heph "github.com/Bayes-Cluster/Next-Hephaestus/internal/client"
	"github.com/spf13/cobra"
)

func withProgress(cmd *cobra.Command) context.Context {
	ctx := cmd.Context()
	if jsonEnabled(cmd) || !isTerminal(cmd.OutOrStdout()) || !isTerminal(cmd.ErrOrStderr()) || cmd.Name() == "mcp" {
		return ctx
	}
	out := cmd.ErrOrStderr()
	return heph.WithRequestProgress(ctx, func() func() {
		const label = "Contacting server..."
		done := make(chan struct{})
		timer := time.AfterFunc(200*time.Millisecond, func() {
			fmt.Fprint(out, label)
			close(done)
		})
		return func() {
			if !timer.Stop() {
				<-done
				fmt.Fprintf(out, "\r%s\r", strings.Repeat(" ", len(label)))
			}
		}
	})
}
