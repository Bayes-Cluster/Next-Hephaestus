package main

import (
	"strings"

	heph "github.com/Bayes-Cluster/Next-Hephaestus/internal/client"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	"github.com/spf13/cobra"
)

// gitCredentialCommand manages the host-to-secret bindings private-repo clones resolve against.
// The token itself lives in the tenant vault; it never passes through the CLI.
func gitCredentialCommand(client commandClient) *cobra.Command {
	root := &cobra.Command{Use: "git-credential", Short: "Bind external Git hosts to vault secrets for private-repo clones"}
	var secret string
	add := clientCommand(client, "add <host>", "Bind a Git host to a vault secret holding username and token keys", cobra.ExactArgs(1), func(cmd *cobra.Command, c *heph.Client, args []string) error {
		item, err := c.BindGitCredential(cmd.Context(), api.GitCredentialBinding{Host: args[0], SecretName: secret})
		if err != nil {
			return err
		}
		return printOutput(cmd, item)
	})
	add.Flags().StringVar(&secret, "secret", "", "vault secret with username and token keys")
	if err := add.MarkFlagRequired("secret"); err != nil {
		panic(err)
	}
	root.AddCommand(add,
		clientCommand(client, "list", "List bound Git hosts", cobra.NoArgs, func(cmd *cobra.Command, c *heph.Client, _ []string) error {
			items, err := c.ListGitCredentials(cmd.Context())
			if err != nil {
				return err
			}
			return printOutput(cmd, items)
		}),
		clientCommand(client, "delete <host>", "Unbind a Git host", cobra.ExactArgs(1), func(cmd *cobra.Command, c *heph.Client, args []string) error {
			return printDeletion(cmd, "host", strings.ToLower(args[0]), c.UnbindGitCredential(cmd.Context(), strings.ToLower(args[0])))
		}))
	return root
}
