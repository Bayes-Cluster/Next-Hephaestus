package main

import (
	"context"
	"fmt"

	heph "github.com/Bayes-Cluster/Next-Hephaestus/internal/client"
	"github.com/spf13/cobra"
)

const groupUsage = "group to act under (default: default_group, then your default group on the server)"

// groupCommand runs a read that acts under a group: --group, else default_group, else the default
// group selected on the server.
func groupCommand[T any](client func() (*heph.Client, error), use, short string, call func(*heph.Client, context.Context, string) (T, error)) *cobra.Command {
	var command *cobra.Command
	command = jsonCommand(client, use, short, func(c *heph.Client, ctx context.Context) (T, error) {
		group, err := resolveGroup(command, "")
		if err != nil {
			return *new(T), err
		}
		return call(c, ctx, group)
	})
	command.Flags().String("group", "", groupUsage)
	return command
}

// groupsCommand adds `heph group`, which lists the caller's groups and selects the default group
// that workloads without a group are charged to.
func groupsCommand(client func() (*heph.Client, error)) *cobra.Command {
	command := &cobra.Command{Use: "group", Short: "List your groups and select the default group"}
	list := &cobra.Command{Use: "ls", Short: "List the groups you belong to", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		c, err := client()
		if err != nil {
			return err
		}
		groups, err := c.Groups(cmd.Context())
		if err != nil {
			return err
		}
		if err := printOutput(cmd, groups); err != nil {
			return err
		}
		if jsonEnabled(cmd) {
			return nil
		}
		local, err := resolveGroup(cmd, "")
		if err != nil {
			return err
		}
		if local != "" {
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "\nCommands on this machine use %s, the local default. Clear it with 'heph config unset default_group'.\n", local)
		}
		return err
	}}
	list.Aliases = []string{"list"}
	use := &cobra.Command{Use: "use group", Short: "Select the group charged when no group is given", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		c, err := client()
		if err != nil {
			return err
		}
		if err := c.SetDefaultGroup(cmd.Context(), args[0]); err != nil {
			return err
		}
		return printStatus(cmd, "Default group set to "+args[0]+".", map[string]string{"group": args[0], "status": "default"})
	}}
	command.AddCommand(list, use)
	return command
}
