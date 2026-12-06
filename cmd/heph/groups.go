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
// that workloads without a group are charged to. Administrators of a group manage its members.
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
	get := &cobra.Command{Use: "get group", Short: "Show a group you administer with its members", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		c, err := client()
		if err != nil {
			return err
		}
		group, err := c.GetGroup(cmd.Context(), args[0])
		if err != nil {
			return err
		}
		return printOutput(cmd, group)
	}}
	member := &cobra.Command{Use: "member", Short: "Manage the members of a group you administer"}
	var role string
	set := &cobra.Command{Use: "set group user", Short: "Add a member or change their role", Args: cobra.ExactArgs(2), RunE: func(cmd *cobra.Command, args []string) error {
		if role != "admin" && role != "member" {
			return fmt.Errorf("--role must be admin or member")
		}
		c, err := client()
		if err != nil {
			return err
		}
		tenant, err := resolveMember(cmd.Context(), c, args[0], args[1], role)
		if err != nil {
			return err
		}
		if err := c.SetGroupMember(cmd.Context(), args[0], tenant, role); err != nil {
			return err
		}
		return printStatus(cmd, args[1]+" is now a "+role+" of "+args[0]+".", map[string]string{"group": args[0], "tenant": tenant, "role": role})
	}}
	set.Flags().StringVar(&role, "role", "member", "member role: admin or member")
	remove := &cobra.Command{Use: "rm group user", Short: "Remove a member", Args: cobra.ExactArgs(2), RunE: func(cmd *cobra.Command, args []string) error {
		c, err := client()
		if err != nil {
			return err
		}
		tenant, err := resolveMember(cmd.Context(), c, args[0], args[1], "")
		if err != nil {
			return err
		}
		if err := c.RemoveGroupMember(cmd.Context(), args[0], tenant); err != nil {
			return err
		}
		return printStatus(cmd, args[1]+" is no longer a member of "+args[0]+".", map[string]string{"group": args[0], "tenant": tenant, "status": "removed"})
	}}
	member.AddCommand(set, remove)
	command.AddCommand(list, use, get, member)
	return command
}

// resolveMember turns a username into the tenant ID a membership change needs. The group's own
// roster answers first and carries suspended and pending members too; adding a member not in
// the group falls back to the member lookup, which lists active tenants only. Two tenants
// sharing a username are refused rather than resolved to one of them.
func resolveMember(ctx context.Context, c *heph.Client, group, user, adding string) (string, error) {
	roster, err := c.GetGroup(ctx, group)
	if err != nil {
		return "", err
	}
	id := ""
	for _, member := range roster.Members {
		if member.Username == user {
			if id != "" {
				return "", fmt.Errorf("username %q matches several tenants", user)
			}
			id = member.TenantID
		}
	}
	if id != "" {
		return id, nil
	}
	if adding == "" {
		return "", fmt.Errorf("no member named %q in %q", user, group)
	}
	candidates, err := c.LookupGroupMembers(ctx, group, user)
	if err != nil {
		return "", err
	}
	for _, candidate := range candidates {
		if candidate.Username == user {
			if id != "" {
				return "", fmt.Errorf("username %q matches several tenants; search with a longer prefix", user)
			}
			id = candidate.ID
		}
	}
	if id == "" {
		return "", fmt.Errorf("no active user named %q", user)
	}
	return id, nil
}
