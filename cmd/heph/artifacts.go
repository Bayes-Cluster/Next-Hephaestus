package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strconv"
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
			a, err := resolveCreatorArtifact(ctx, c, kind, name, createGroup)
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
		a, err := resolveCreatorArtifact(ctx, c, kind, name, in.Group)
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
	var removeGroup string
	remove := namedCommand(client, "delete", "Remove an artifact from the registry", func(ctx context.Context, c *heph.Client, cmd *cobra.Command, name string) error {
		a, err := resolveArtifact(ctx, c, kind, name, removeGroup)
		if err != nil {
			return err
		}
		return printDeletion(cmd, "name", name, c.DeleteArtifact(ctx, a.ID))
	})
	remove.Flags().StringVar(&removeGroup, "group", "", "group ID of the artifact")
	recovery := clientCommand(client, "retry-recovery <id> <version>", "Resume an artifact import whose archive recovery is paused",
		cobra.ExactArgs(2), func(cmd *cobra.Command, c *heph.Client, args []string) error {
			version, err := strconv.Atoi(args[1])
			if err != nil || version < 1 {
				return fmt.Errorf("version must be a positive integer")
			}
			group, err := resolveGroup(cmd, "")
			if err != nil {
				return err
			}
			out, err := c.RetryArchiveRecovery(cmd.Context(), args[0], version, group)
			if err != nil {
				return err
			}
			return printOutput(cmd, out)
		})
	recovery.Flags().String("group", "", "group to charge a retry copy under")
	root.AddCommand(create, update, publish, load, remove, recovery, saveCommand(client, &kind, &description, &tags))
	for _, cmd := range root.Commands() {
		cmd.PreRunE = validateFlags
	}
	return root
}

// saveCommand adds `heph artifact save <job-uid>`, which shares the Web's save action: the run
// directory a finished job retained becomes the next version of an artifact.
func saveCommand(client func() (*heph.Client, error), kind, description, tags *string) *cobra.Command {
	var name, group string
	var groupOwned bool
	var key string
	save := &cobra.Command{
		Use:   "save <job-uid>",
		Short: "Save a finished job's run directory as an artifact version",
		Long: `Save the run directory that a finished job retained as the next version of an artifact.

The first save of a name registers the artifact with version 1, later saves of the same name
append versions. The transfer is recorded now and copied by a background Job; follow its result
with 'heph artifact get'. The job UID of a run whose Pods are gone is in the dashboard's job link
and in 'heph ps --history --json'.

Retrying the same command presents the same idempotency key and returns the version the first
request stored instead of saving again. Pass --idempotency-key to save the same run again as a
further version.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if groupOwned && group == "" {
				return fmt.Errorf("--group-owned requires --group")
			}
			t := *kind
			if t == "" {
				t = "dataset"
			}
			req := api.SaveJobArtifactRequest{
				CreateArtifactRequest: api.CreateArtifactRequest{Name: name, Type: t,
					GroupID: ownedBy(groupOwned, group), Description: *description, Tags: splitTags(*tags)},
			}
			req.IdempotencyKey = key
			if key == "" {
				req.IdempotencyKey = saveJobKey(args[0], group, req)
			}
			c, err := client()
			if err != nil {
				return err
			}
			imported, err := c.SaveJobArtifact(cmd.Context(), args[0], req, group)
			if err != nil {
				return err
			}
			return printOutput(cmd, imported)
		},
	}
	save.Flags().StringVar(&name, "name", "", "name of the artifact the version belongs to")
	_ = save.MarkFlagRequired("name")
	save.Flags().StringVar(&group, "group", "", "group the job ran under; charges the transfer (default: your default group)")
	save.Flags().BoolVar(&groupOwned, "group-owned", false, "register a new artifact as group-owned by the job's group")
	save.Flags().StringVar(&key, "idempotency-key", "", "key that identifies this save (default: derived from the request)")
	save.Flags().StringVar(description, "description", "", "Description of a new artifact")
	save.Flags().StringVar(tags, "tags", "", "Comma-separated tags of a new artifact")
	return save
}

// saveJobKey derives the idempotency key of a save from its request, so re-running the same
// command retries the same request and returns the version it stored.
func saveJobKey(uid, group string, req api.SaveJobArtifactRequest) string {
	sum := sha256.Sum256([]byte(strings.Join([]string{uid, group, req.Name, req.Type, req.GroupID}, "\x00")))
	return hex.EncodeToString(sum[:])
}

func ownedBy(groupOwned bool, group string) string {
	if groupOwned {
		return group
	}
	return ""
}

// splitTags reads a comma-separated tag list. An empty list removes every tag.
func splitTags(value string) []string {
	if value == "" {
		return []string{}
	}
	return strings.Split(value, ",")
}

func resolveArtifact(ctx context.Context, c *heph.Client, kind, name, group string) (api.Artifact, error) {
	return resolveAdmittedArtifact(ctx, c, kind, name, group, func(a api.Artifact) bool { return a.Owned }, "")
}

// resolveCreatorArtifact finds the artifact whose next version the caller may fill. Filling
// stays with the creator, so a group administrator resolves nothing here instead of allocating
// a version the server would refuse.
func resolveCreatorArtifact(ctx context.Context, c *heph.Client, kind, name, group string) (api.Artifact, error) {
	return resolveAdmittedArtifact(ctx, c, kind, name, group, func(a api.Artifact) bool { return a.Creator },
		" (only its creator adds versions)")
}

// resolveAdmittedArtifact names one artifact of the listing the caller may act on: within a
// group only what the caller manages or fills, whichever the predicate admits. An ID also
// names a personal artifact the listing leaves out, such as one owned by another group of the
// caller.
func resolveAdmittedArtifact(ctx context.Context, c *heph.Client, kind, name, group string,
	admitted func(api.Artifact) bool, refusalSuffix string,
) (api.Artifact, error) {
	list, err := c.AllArtifacts(ctx, api.ArtifactListOptions{Type: kind}, group)
	if err != nil {
		return api.Artifact{}, err
	}
	if group != "" {
		for _, a := range list {
			if admitted(a) && a.Owner == "group/"+group && (a.ID == name || a.Name == name) {
				return a, nil
			}
		}
		return api.Artifact{}, fmt.Errorf("artifact %q is unavailable in group %q%s", name, group, refusalSuffix)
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
