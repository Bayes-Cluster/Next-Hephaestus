package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	heph "github.com/Bayes-Cluster/Next-Hephaestus/internal/client"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	"github.com/spf13/cobra"
)

func tokenCommand(client func() (*heph.Client, error)) *cobra.Command {
	root := &cobra.Command{
		Use: "token", Short: "Manage personal API tokens",
		// Cobra runs only the nearest PersistentPreRunE, so chain the root hook by hand or the
		// token commands lose the progress context the root sets.
		PersistentPreRunE: func(cmd *cobra.Command, args []string) error {
			for parent := cmd; parent != nil; parent = parent.Parent() {
				if parent.PersistentPreRun != nil {
					parent.PersistentPreRun(cmd, args)
					break
				}
			}
			if os.Getenv("HEPH_TOKEN") != "" {
				return errors.New("token management requires heph login with HEPH_TOKEN unset")
			}
			return nil
		},
	}
	var req api.CreateAPITokenRequest
	var lifetime time.Duration
	create := &cobra.Command{
		Use: "create", Short: "Create a token and print its secret once", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if lifetime%time.Second != 0 {
				return errors.New("--expires-in must be a whole number of seconds")
			}
			req.ExpiresIn = int64(lifetime / time.Second)
			c, err := client()
			if err != nil {
				return err
			}
			created, err := c.CreateAPIToken(cmd.Context(), req)
			if err != nil {
				return err
			}
			if jsonEnabled(cmd) {
				return printJSON(cmd.OutOrStdout(), created)
			}
			_, err = fmt.Fprintln(cmd.OutOrStdout(), created.Token)
			return err
		},
	}
	create.Flags().StringVar(&req.Name, "name", "", "Token name")
	create.Flags().StringSliceVar(&req.Scope, "scope", nil, "Scopes (read:rest, rest, mcp)")
	create.Flags().DurationVar(&lifetime, "expires-in", 24*time.Hour, "Token lifetime (60s to 8760h)")
	_ = create.MarkFlagRequired("name")
	_ = create.MarkFlagRequired("scope")
	list := jsonCommand(client, "ls", "List personal API token metadata", func(c *heph.Client, ctx context.Context) ([]api.APIToken, error) {
		return c.APITokens(ctx)
	})
	revoke := &cobra.Command{Use: "revoke ID", Short: "Revoke a personal API token", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			if err := c.RevokeAPIToken(cmd.Context(), args[0]); err != nil {
				return err
			}
			return printStatus(cmd, "Token revoked.", map[string]string{"status": "revoked"})
		}}
	root.AddCommand(create, list, revoke)
	return root
}
