package main

import (
	"context"
	"fmt"

	heph "github.com/Bayes-Cluster/Next-Hephaestus/internal/client"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	"github.com/spf13/cobra"
)

func artifactCommand(client func() (*heph.Client, error)) *cobra.Command {
	root := &cobra.Command{Use: "artifact", Short: "Manage datasets and models"}
	var kind string
	root.PersistentFlags().StringVar(&kind, "type", "", "artifact type (dataset or model)")
	validateType := func(_ *cobra.Command, _ []string) error {
		if kind != "" && kind != "dataset" && kind != "model" {
			return fmt.Errorf("--type must be dataset or model")
		}
		return nil
	}
	root.AddCommand(groupCommand(client, "ls", "List private and public artifacts", func(c *heph.Client, ctx context.Context, group string) ([]api.Artifact, error) {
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
	create := namedCommand(client, "create", "Register an artifact or allocate its next version", func(ctx context.Context, c *heph.Client, cmd *cobra.Command, name string) error {
		if nextVersion {
			a, err := resolveArtifact(ctx, c, kind, name)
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
		a, err := c.CreateArtifact(ctx, api.CreateArtifactRequest{Name: name, Type: t})
		if err != nil {
			return err
		}
		return printOutput(cmd, a)
	})
	create.Flags().BoolVar(&nextVersion, "new-version", false, "allocate the next version of an existing artifact")
	var publishVersion int
	publish := namedCommand(client, "publish", "Request public approval for a version", func(ctx context.Context, c *heph.Client, cmd *cobra.Command, name string) error {
		a, err := resolveArtifact(ctx, c, kind, name)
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
	var in api.ImportArtifactRequest
	load := namedCommand(client, "import", "Copy data into a private artifact version", func(ctx context.Context, c *heph.Client, cmd *cobra.Command, name string) error {
		a, err := resolveArtifact(ctx, c, kind, name)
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
	load.Flags().StringVar(&in.Source, "source", "", "workspace:relative/path or ext-s3://source/prefix")
	_ = load.MarkFlagRequired("source")
	remove := namedCommand(client, "delete", "Remove an artifact from the registry", func(ctx context.Context, c *heph.Client, cmd *cobra.Command, name string) error {
		a, err := resolveArtifact(ctx, c, kind, name)
		if err != nil {
			return err
		}
		return printDeletion(cmd, "name", name, c.DeleteArtifact(ctx, a.ID))
	})
	root.AddCommand(create, publish, load, remove)
	for _, cmd := range root.Commands() {
		cmd.PreRunE = validateType
	}
	return root
}

func resolveArtifact(ctx context.Context, c *heph.Client, kind, name string) (api.Artifact, error) {
	list, err := c.ListArtifacts(ctx, kind, "")
	if err != nil {
		return api.Artifact{}, err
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
