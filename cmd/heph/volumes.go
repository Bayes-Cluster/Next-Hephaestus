package main

import (
	"context"
	"fmt"
	"strings"
	"text/tabwriter"

	heph "github.com/Bayes-Cluster/Next-Hephaestus/internal/mcp"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	"github.com/spf13/cobra"
	"k8s.io/utils/ptr"
)

func workloadStorageFlags(cmd *cobra.Command) func(*api.WorkloadStorage) error {
	var shm, scratch string
	var mounts, secrets []string
	var workspace, noWorkspace bool
	flags := cmd.Flags()
	flags.StringVar(&shm, "shm-size", "", "memory-backed /dev/shm size (e.g. 1Gi)")
	flags.StringVar(&scratch, "scratch-size", "", "pod-local /scratch size (e.g. 10Gi)")
	flags.StringArrayVar(&mounts, "mount", nil, "volume, dataset, s3:// or ext-s3:// mount (repeatable)")
	flags.StringArrayVar(&secrets, "env-secret", nil, "inject a tenant vault secret (repeatable)")
	flags.BoolVar(&workspace, "mount-workspace", true, "mount the tenant workspace")
	flags.BoolVar(&noWorkspace, "no-workspace", false, "skip mounting the tenant workspace")
	cmd.MarkFlagsMutuallyExclusive("mount-workspace", "no-workspace")
	return func(opts *api.WorkloadStorage) error {
		opts.EnvSecrets = append(opts.EnvSecrets, secrets...)
		if flags.Changed("shm-size") {
			opts.SHMSize = shm
		}
		if flags.Changed("scratch-size") {
			opts.ScratchSize = scratch
		}
		if flags.Changed("mount-workspace") {
			opts.MountWorkspace = ptr.To(workspace)
		}
		if flags.Changed("no-workspace") {
			opts.MountWorkspace = ptr.To(!noWorkspace)
		}
		for _, raw := range mounts {
			mount, err := api.ParseMount(raw)
			if err != nil {
				return err
			}
			opts.Mounts = append(opts.Mounts, mount)
		}
		return nil
	}
}

func volumeCommand(client func() (*heph.Client, error)) *cobra.Command {
	var asJSON bool
	root := &cobra.Command{Use: "volume", Short: "Manage tenant persistent volumes"}
	root.PersistentFlags().BoolVar(&asJSON, "json", false, "write JSON output")
	show := func(cmd *cobra.Command, volumes []api.VolumeInfo, single bool) error {
		if asJSON {
			if single {
				return printJSON(cmd.OutOrStdout(), volumes[0])
			}
			return printJSON(cmd.OutOrStdout(), volumes)
		}
		out := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 4, 2, ' ', 0)
		fmt.Fprintln(out, "NAME\tSTORAGE CLASS\tACCESS MODE\tSIZE\tPHASE\tMOUNTED BY")
		for _, v := range volumes {
			refs := make([]string, 0, len(v.MountedBy))
			for _, ref := range v.MountedBy {
				refs = append(refs, ref.Kind+"/"+ref.Name)
			}
			fmt.Fprintf(out, "%s\t%s\t%s\t%s\t%s\t%s\n", v.Name, v.StorageClass, v.AccessMode, v.Size, v.Phase, strings.Join(refs, ", "))
		}
		return out.Flush()
	}
	root.AddCommand(&cobra.Command{Use: "list", Aliases: []string{"ls"}, Short: "List tenant volumes", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			volumes, err := c.ListVolumes(cmd.Context())
			if err != nil {
				return err
			}
			return show(cmd, volumes, false)
		}})
	var req api.CreateVolumeRequest
	create := namedCommand(client, "create", "Create a volume", func(ctx context.Context, c *heph.Client, cmd *cobra.Command, name string) error {
		in := req
		in.Name = name
		v, err := c.CreateVolume(ctx, in)
		if err != nil {
			return err
		}
		return show(cmd, []api.VolumeInfo{v}, true)
	})
	create.Flags().StringVar(&req.Size, "size", "", "initial size (e.g. 20Gi)")
	create.Flags().StringVar(&req.StorageClass, "storage-class", "", "allowed StorageClass (defaults to the tenant profile)")
	create.Flags().StringVar(&req.AccessMode, "access-mode", "", "PVC access mode (defaults to the StorageClass profile's first mode)")
	_ = create.MarkFlagRequired("size")
	var resizeReq api.ResizeVolumeRequest
	resize := namedCommand(client, "resize", "Expand a volume", func(ctx context.Context, c *heph.Client, cmd *cobra.Command, name string) error {
		v, err := c.ResizeVolume(ctx, name, resizeReq)
		if err != nil {
			return err
		}
		return show(cmd, []api.VolumeInfo{v}, true)
	})
	resize.Flags().StringVar(&resizeReq.Size, "size", "", "new size (e.g. 40Gi)")
	_ = resize.MarkFlagRequired("size")
	root.AddCommand(create, resize, namedCommand(client, "delete", "Delete an unused volume", func(ctx context.Context, c *heph.Client, cmd *cobra.Command, name string) error {
		if err := c.DeleteVolume(ctx, name); err != nil {
			return err
		}
		if asJSON {
			return printJSON(cmd.OutOrStdout(), map[string]string{"name": name, "status": "deleted"})
		}
		_, err := fmt.Fprintln(cmd.OutOrStdout(), name)
		return err
	}))
	return root
}
