package main

import (
	"context"
	"fmt"
	"strings"

	heph "github.com/Bayes-Cluster/Next-Hephaestus/internal/client"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	"github.com/spf13/cobra"
	"k8s.io/utils/ptr"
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
	var list api.ArtifactListOptions
	ls := groupCommand(client, "ls", "List private, group, and public artifacts", func(c *heph.Client, ctx context.Context, group string) (api.ArtifactPage, error) {
		list.Type = kind
		return c.ListArtifacts(ctx, list, group)
	})
	ls.Flags().StringVar(&list.Query, "q", "", "Match artifacts whose name contains this text")
	ls.Flags().StringVar(&list.Tag, "tag", "", "Match artifacts carrying this tag")
	ls.Flags().StringVar(&list.Visibility, "visibility", "", "private, group, or public")
	ls.Flags().IntVar(&list.Limit, "limit", 50, "Maximum artifacts to return")
	ls.Flags().IntVar(&list.Offset, "offset", 0, "Artifacts to skip")
	root.AddCommand(ls)
	root.AddCommand(clientCommand(client, "get <id>", "Show an artifact by ID", cobra.ExactArgs(1), func(cmd *cobra.Command, c *heph.Client, args []string) error {
		item, err := c.GetArtifact(cmd.Context(), args[0])
		if err != nil {
			return err
		}
		return printOutput(cmd, item)
	}))

	var description, tags string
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
		a, err := c.CreateArtifact(ctx, api.CreateArtifactRequest{Name: name, Type: t, GroupID: createGroup, Description: description, Tags: splitTags(tags)})
		if err != nil {
			return err
		}
		return printOutput(cmd, a)
	})
	create.Flags().BoolVar(&nextVersion, "new-version", false, "allocate the next version of an existing artifact")
	create.Flags().StringVar(&createGroup, "group", "", "group ID for a group-owned artifact")
	create.Flags().StringVar(&description, "description", "", "Description of the artifact")
	create.Flags().StringVar(&tags, "tags", "", "Comma-separated tags of the artifact")
	var updateGroup string
	update := namedCommand(client, "update", "Change the description or tags of an artifact", func(ctx context.Context, c *heph.Client, cmd *cobra.Command, name string) error {
		var patch api.ArtifactPatch
		if cmd.Flags().Changed("description") {
			patch.Description = ptr.To(description)
		}
		if cmd.Flags().Changed("tags") {
			patch.Tags = splitTags(tags)
		}
		if patch.Description == nil && patch.Tags == nil {
			return fmt.Errorf("pass --description or --tags")
		}
		a, err := resolveArtifact(ctx, c, kind, name, updateGroup)
		if err != nil {
			return err
		}
		updated, err := c.UpdateArtifact(ctx, a.ID, patch)
		if err != nil {
			return err
		}
		return printOutput(cmd, updated)
	})
	update.Flags().StringVar(&updateGroup, "group", "", "group ID of the artifact")
	update.Flags().StringVar(&description, "description", "", "New description of the artifact")
	update.Flags().StringVar(&tags, "tags", "", "Comma-separated tags to set. An empty value removes every tag")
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
	root.AddCommand(create, update, publish, load, remove)
	for _, cmd := range root.Commands() {
		cmd.PreRunE = validateFlags
	}
	return root
}

// splitTags reads a comma-separated tag list. An empty list removes every tag.
func splitTags(value string) []string {
	if value == "" {
		return []string{}
	}
	return strings.Split(value, ",")
}

func resolveArtifact(ctx context.Context, c *heph.Client, kind, name, group string) (api.Artifact, error) {
	list, err := c.AllArtifacts(ctx, api.ArtifactListOptions{Type: kind}, group)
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
	// An ID also names an artifact the listing of this group leaves out, such as one owned by
	// another group of the caller.
	if a, err := c.GetArtifact(ctx, name); err == nil {
		return a, nil
	}
	return api.Artifact{}, fmt.Errorf("artifact %q is unavailable", name)
}
