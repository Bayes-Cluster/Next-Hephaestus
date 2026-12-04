package main

import (
	"context"
	"fmt"
	"strings"

	heph "github.com/Bayes-Cluster/Next-Hephaestus/internal/client"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	"github.com/spf13/cobra"
)

func artifactCommand(client func() (*heph.Client, error)) *cobra.Command {
	root := &cobra.Command{Use: "artifact", Short: "Manage datasets and models"}
	var kind string
	root.PersistentFlags().StringVar(&kind, "type", "", "artifact type (dataset or model)")
	validateFlags := func(cmd *cobra.Command, _ []string) error {
		if kind != "" && kind != "dataset" && kind != "model" {
			return fmt.Errorf("--type must be dataset or model")
		}
		if group := cmd.Flags().Lookup("group"); group != nil && group.Changed && strings.TrimSpace(group.Value.String()) == "" {
			return fmt.Errorf("--group must not be empty or whitespace")
		}
		return nil
	}
	root.AddCommand(groupCommand(client, "ls", "List private, group, and public artifacts", func(c *heph.Client, ctx context.Context, group string) ([]api.Artifact, error) {
		return c.ListArtifacts(ctx, kind, group)
	}))
	root.AddCommand(clientCommand(client, "get <id>", "Show an artifact by ID", cobra.ExactArgs(1), func(cmd *cobra.Command, c *heph.Client, args []string) error {
		item, err := c.GetArtifact(cmd.Context(), args[0])
		if err != nil {
			return err
		}
		return printOutput(cmd, item)
	}))

	var nextVersion bool
	var createGroup string
	create := namedCommand(client, "create", "Register an artifact or allocate its next version", func(ctx context.Context, c *heph.Client, cmd *cobra.Command, name string) error {
		if nextVersion {
			a, err := resolveArtifact(ctx, c, kind, name, createGroup)
			if err != nil {
				return err
			}
			version, err := c.NewArtifactVersion(ctx, a.ID)
			if err != nil {
				return err
			}
			return printOutput(cmd, version)
		}
		t := kind
		if t == "" {
			t = "dataset"
		}
		a, err := c.CreateArtifact(ctx, api.CreateArtifactRequest{Name: name, Type: t, GroupID: createGroup})
		if err != nil {
			return err
		}
		return printOutput(cmd, a)
	})
	create.Flags().BoolVar(&nextVersion, "new-version", false, "allocate the next version of an existing artifact")
	create.Flags().StringVar(&createGroup, "group", "", "group ID for a group-owned artifact")
	var publishVersion int
	var publishGroup string
	publish := namedCommand(client, "publish", "Publish a version to its group or request public publication", func(ctx context.Context, c *heph.Client, cmd *cobra.Command, name string) error {
		a, err := resolveArtifact(ctx, c, kind, name, publishGroup)
		if err != nil {
			return err
		}
		v, err := c.PublishArtifact(ctx, a.ID, api.PublishArtifactRequest{Version: publishVersion})
		if err != nil {
			return err
		}
		return printOutput(cmd, v)
	})
	publish.Flags().IntVar(&publishVersion, "version", 1, "version number")
	publish.Flags().StringVar(&publishGroup, "group", "", "group ID of the artifact")
	var in api.ImportArtifactRequest
	load := namedCommand(client, "import", "Copy data into a private artifact version", func(ctx context.Context, c *heph.Client, cmd *cobra.Command, name string) error {
		a, err := resolveArtifact(ctx, c, kind, name, in.Group)
		if err != nil {
			return err
		}
		job, err := c.ImportArtifact(ctx, a.ID, in)
		if err != nil {
			return err
		}
		return printOutput(cmd, job)
	})
	load.Flags().IntVar(&in.Version, "version", 1, "version number")
	load.Flags().StringVar(&in.Group, "group", "", "billing group ID for import")
	load.Flags().StringVar(&in.Source, "source", "", "workspace:relative/path or ext-s3://source/prefix")
	_ = load.MarkFlagRequired("source")
	remove := namedCommand(client, "delete", "Remove an artifact from the registry", func(ctx context.Context, c *heph.Client, cmd *cobra.Command, name string) error {
		a, err := resolveArtifact(ctx, c, kind, name, "")
		if err != nil {
			return err
		}
		return printDeletion(cmd, "name", name, c.DeleteArtifact(ctx, a.ID))
	})
	root.AddCommand(create, publish, load, remove)
	for _, cmd := range root.Commands() {
		cmd.PreRunE = validateFlags
	}
	return root
}

func resolveArtifact(ctx context.Context, c *heph.Client, kind, name, group string) (api.Artifact, error) {
	list, err := c.ListArtifacts(ctx, kind, group)
	if err != nil {
		return api.Artifact{}, err
	}
	if group != "" {
		for _, a := range list {
			if a.Owned && a.Owner == "group/"+group && (a.ID == name || a.Name == name) {
				return a, nil
			}
		}
		return api.Artifact{}, fmt.Errorf("artifact %q is unavailable in group %q", name, group)
	}
	for _, a := range list {
		if a.ID == name {
			return a, nil
		}
	}
	user, err := c.WhoAmI(ctx)
	if err != nil {
		return api.Artifact{}, err
	}
	for _, a := range list {
		// Tenant namespace contains the immutable slug, even after a rename.
		if a.Name == name && a.Owner != "public" && user.Namespace == "u-"+a.Owner {
			return a, nil
		}
	}
	return api.Artifact{}, fmt.Errorf("artifact %q is unavailable", name)
}
