package main

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"strings"

	heph "github.com/Bayes-Cluster/Next-Hephaestus/internal/mcp"
	"github.com/spf13/cobra"
)

func secretCommand(client commandClient) *cobra.Command {
	var asJSON bool
	root := &cobra.Command{Use: "secret", Short: "Manage tenant vault secrets"}
	root.PersistentFlags().BoolVar(&asJSON, "json", false, "write JSON metadata")
	root.AddCommand(clientCommand(client, "list", "List secret metadata", cobra.NoArgs, func(cmd *cobra.Command, c *heph.Client, _ []string) error {
		items, err := c.ListSecrets(cmd.Context())
		if err != nil {
			return err
		}
		if asJSON {
			return printJSON(cmd.OutOrStdout(), items)
		}
		for _, item := range items {
			fmt.Fprintf(cmd.OutOrStdout(), "%s\t%s\n", item.Name, strings.Join(item.Keys, ","))
		}
		return nil
	}), clientCommand(client, "delete <name>", "Delete a vault secret", cobra.ExactArgs(1), func(cmd *cobra.Command, c *heph.Client, args []string) error {
		return c.DeleteSecret(cmd.Context(), args[0])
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
		if asJSON {
			return printJSON(cmd.OutOrStdout(), item)
		}
		_, err = fmt.Fprintf(cmd.OutOrStdout(), "%s\t%s\n", item.Name, strings.Join(item.Keys, ","))
		return err
	})
	set.Flags().StringVar(&filename, "from-env-file", "", "read KEY=VAL assignments from a file")
	root.AddCommand(set)
	return root
}

func loadSecretEnv(filename string, values map[string]string) error {
	file, err := os.Open(filename)
	if err != nil {
		return err
	}
	defer file.Close()
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 4096), 512<<10)
	for number := 1; scanner.Scan(); number++ {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, value, ok := strings.Cut(scanner.Text(), "=")
		key = strings.TrimSpace(key)
		if !ok || key == "" {
			return fmt.Errorf("invalid env-file assignment at line %d", number)
		}
		values[key] = value
	}
	return scanner.Err()
}
