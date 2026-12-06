package main

import (
	"context"

	heph "github.com/Bayes-Cluster/Next-Hephaestus/internal/client"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	"github.com/spf13/cobra"
	"k8s.io/utils/ptr"
)

func workloadStorageFlags(cmd *cobra.Command) func(*api.WorkloadStorage) error {
	var shm, scratch string
	var mounts, secrets, bindings []string
	var workspace, noWorkspace bool
	flags := cmd.Flags()
	flags.StringVar(&shm, "shm-size", "", "memory-backed /dev/shm size (e.g. 1Gi)")
	flags.StringVar(&scratch, "scratch-size", "", "pod-local /scratch size (e.g. 10Gi)")
	flags.StringArrayVar(&mounts, "mount", nil, "volume, dataset, s3:// or ext-s3:// mount (repeatable)")
	flags.StringArrayVar(&bindings, "bind", nil, "bind artifact:owner/name@vN:/path[:ro|:rw], artifact:group/group-id/name@vN:/path:ro, or run:name:/path:ro (repeatable)")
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
		for _, raw := range bindings {
			binding, err := api.ParseBinding(raw)
			if err != nil {
				return err
			}
			opts.Bindings = append(opts.Bindings, binding)
		}
		return nil
	}
}

func volumeCommand(client func() (*heph.Client, error)) *cobra.Command {
	root := &cobra.Command{Use: "volume", Short: "Manage tenant persistent volumes"}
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
			return printOutput(cmd, volumes)
		}})
	root.AddCommand(&cobra.Command{Use: "classes", Short: "List the StorageClasses volumes may use", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			classes, err := c.StorageClasses(cmd.Context())
			if err != nil {
				return err
			}
			return printOutput(cmd, classes)
		}})
	var req api.CreateVolumeRequest
	create := namedCommand(client, "create", "Create a volume", func(ctx context.Context, c *heph.Client, cmd *cobra.Command, name string) error {
		in := req
		in.Name = name
		v, err := c.CreateVolume(ctx, in)
		if err != nil {
			return err
		}
		return printOutput(cmd, v)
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
		return printOutput(cmd, v)
	})
	resize.Flags().StringVar(&resizeReq.Size, "size", "", "new size (e.g. 40Gi)")
	_ = resize.MarkFlagRequired("size")
	root.AddCommand(create, resize, namedCommand(client, "delete", "Delete an unused volume", func(ctx context.Context, c *heph.Client, cmd *cobra.Command, name string) error {
		return printDeletion(cmd, "name", name, c.DeleteVolume(ctx, name))
	}))
	return root
}
