package main

import (
	"errors"
	"io"
	"maps"
	"os"
	"strings"

	heph "github.com/Bayes-Cluster/Next-Hephaestus/internal/client"
	"github.com/joho/godotenv"
	"github.com/spf13/cobra"
)

func secretCommand(client commandClient) *cobra.Command {
	root := &cobra.Command{Use: "secret", Short: "Manage tenant vault secrets"}
	root.AddCommand(clientCommand(client, "list", "List secret metadata", cobra.NoArgs, func(cmd *cobra.Command, c *heph.Client, _ []string) error {
		items, err := c.ListSecrets(cmd.Context())
		if err != nil {
			return err
		}
		return printOutput(cmd, items)
	}), clientCommand(client, "delete <name>", "Delete a vault secret", cobra.ExactArgs(1), func(cmd *cobra.Command, c *heph.Client, args []string) error {
		return printDeletion(cmd, "name", args[0], c.DeleteSecret(cmd.Context(), args[0]))
	}))
	var filename string
	set := clientCommand(client, "set <name> [KEY=VAL...]", "Create or replace a vault secret", cobra.MinimumNArgs(1), func(cmd *cobra.Command, c *heph.Client, args []string) error {
		values := map[string]string{}
		if filename != "" {
			if err := loadSecretEnv(filename, values); err != nil {
				return err
			}
		}
		for _, pair := range args[1:] {
			key, value, ok := strings.Cut(pair, "=")
			if !ok || key == "" {
				return errors.New("expected KEY=VAL secret assignment")
			}
			values[key] = value
		}
		item, err := c.SetSecret(cmd.Context(), args[0], values)
		if err != nil {
			return err
		}
		return printOutput(cmd, item)
	})
	set.Flags().StringVar(&filename, "from-env-file", "", "read assignments from a dotenv file")
	root.AddCommand(set)
	return root
}

func loadSecretEnv(filename string, values map[string]string) error {
	file, err := os.Open(filename)
	if err != nil {
		return err
	}
	defer file.Close()
	const limit = 1 << 20
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil {
		return err
	}
	if len(data) > limit {
		return errors.New("dotenv file exceeds 1 MiB")
	}
	parsed, err := godotenv.UnmarshalBytes(data)
	if _, emptyKey := parsed[""]; err != nil || emptyKey {
		return errors.New("invalid dotenv file")
	}
	maps.Copy(values, parsed)
	return nil
}
