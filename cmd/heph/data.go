package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"

	heph "github.com/Bayes-Cluster/Next-Hephaestus/internal/mcp"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/storage"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	"github.com/spf13/cobra"
	"k8s.io/utils/ptr"
)

type commandClient func() (*heph.Client, error)

func clientCommand(client commandClient, use, short string, args cobra.PositionalArgs, run func(*cobra.Command, *heph.Client, []string) error) *cobra.Command {
	return &cobra.Command{Use: use, Short: short, Args: args, RunE: func(cmd *cobra.Command, args []string) error {
		c, err := client()
		if err != nil {
			return err
		}
		return run(cmd, c, args)
	}}
}

func dataCommand(client commandClient) *cobra.Command {
	var asJSON, recursive bool
	root := &cobra.Command{Use: "data", Short: "Manage tenant object storage and exports"}
	root.PersistentFlags().BoolVar(&asJSON, "json", false, "write JSON output")
	for _, mode := range []string{"ls", "du"} {
		root.AddCommand(clientCommand(client, mode+" [path]", "Read tenant object storage", cobra.MaximumNArgs(1), func(cmd *cobra.Command, c *heph.Client, args []string) error {
			prefix := ""
			if len(args) == 1 {
				prefix = args[0]
			}
			list, err := c.ListData(cmd.Context(), prefix, false)
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if mode == "du" {
				if asJSON {
					return printJSON(out, list.DataUsage)
				}
				_, err = fmt.Fprintf(out, "%d bytes across %d objects\n", list.TotalBytes, list.ObjectCount)
				return err
			}
			if asJSON {
				return printJSON(out, list)
			}
			for _, p := range list.Prefixes {
				fmt.Fprintln(out, p)
			}
			for _, obj := range list.Objects {
				fmt.Fprintf(out, "%d\t%s\n", obj.Size, obj.Path)
			}
			return nil
		}))
	}
	rm := clientCommand(client, "rm <path>", "Delete an object or prefix", cobra.ExactArgs(1), func(cmd *cobra.Command, c *heph.Client, args []string) error {
		if err := c.DeleteData(cmd.Context(), args[0], recursive); err != nil {
			return err
		}
		if asJSON {
			return printJSON(cmd.OutOrStdout(), map[string]string{"path": args[0], "status": "deleted"})
		}
		return nil
	})
	rm.Flags().BoolVar(&recursive, "recursive", false, "delete objects below the prefix")
	root.AddCommand(rm)
	for _, mode := range []string{"put", "get"} {
		use := mode + " <remote_path> <local_path>"
		if mode == "put" {
			use = mode + " <local_file_or_dir> <remote_path>"
		}
		root.AddCommand(clientCommand(client, use, "Transfer data directly with S3", cobra.ExactArgs(2), func(cmd *cobra.Command, c *heph.Client, args []string) error {
			run := downloadData
			if mode == "put" {
				run = uploadData
			}
			usage, err := run(cmd.Context(), c, args[0], args[1])
			if err != nil {
				return err
			}
			if asJSON {
				return printJSON(cmd.OutOrStdout(), usage)
			}
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "%d bytes across %d objects\n", usage.TotalBytes, usage.ObjectCount)
			return err
		}))
	}
	var req api.ExportRequest
	export := clientCommand(client, "export", "Queue a durable S3 export", cobra.NoArgs, func(cmd *cobra.Command, c *heph.Client, _ []string) error {
		item, err := c.ExportData(cmd.Context(), req)
		if err != nil {
			return err
		}
		if asJSON {
			return printJSON(cmd.OutOrStdout(), item)
		}
		_, err = fmt.Fprintf(cmd.OutOrStdout(), "%s\t%s\n", item.ID, item.Status)
		return err
	})
	export.Flags().StringVar(&req.From, "from", "", "workspace:/path or vol:<name>:/path")
	export.Flags().StringVar(&req.To, "to", "", "s3://prefix or ext-s3://source/prefix")
	_ = export.MarkFlagRequired("from")
	_ = export.MarkFlagRequired("to")
	root.AddCommand(export, clientCommand(client, "exports", "List durable exports", cobra.NoArgs, func(cmd *cobra.Command, c *heph.Client, _ []string) error {
		items, err := c.ListExports(cmd.Context())
		if err != nil {
			return err
		}
		if asJSON {
			return printJSON(cmd.OutOrStdout(), items)
		}
		for _, item := range items {
			fmt.Fprintf(cmd.OutOrStdout(), "%s\t%s\t%d\t%s\t%s\n", item.ID, item.Status, item.Attempts, item.Destination, item.ErrorMessage)
		}
		return nil
	}), clientCommand(client, "export-retry <id>", "Retry a failed export", cobra.ExactArgs(1), func(cmd *cobra.Command, c *heph.Client, args []string) error {
		item, err := c.RetryExport(cmd.Context(), args[0])
		if err != nil {
			return err
		}
		if asJSON {
			return printJSON(cmd.OutOrStdout(), item)
		}
		_, err = fmt.Fprintf(cmd.OutOrStdout(), "%s\t%s\n", item.ID, item.Status)
		return err
	}), sourceCommand(client, &asJSON))
	return root
}

func sourceCommand(client commandClient, asJSON *bool) *cobra.Command {
	root := &cobra.Command{Use: "source", Short: "Manage external S3 sources"}
	root.AddCommand(clientCommand(client, "list", "List external S3 sources", cobra.NoArgs, func(cmd *cobra.Command, c *heph.Client, _ []string) error {
		items, err := c.ListStorageSources(cmd.Context())
		if err != nil {
			return err
		}
		if *asJSON {
			return printJSON(cmd.OutOrStdout(), items)
		}
		for _, item := range items {
			fmt.Fprintf(cmd.OutOrStdout(), "%s\t%s\t%s\t%s\n", item.Name, item.Endpoint, item.Bucket, item.Prefix)
		}
		return nil
	}), clientCommand(client, "delete <name>", "Delete an external S3 source", cobra.ExactArgs(1), func(cmd *cobra.Command, c *heph.Client, args []string) error {
		return c.DeleteStorageSource(cmd.Context(), args[0])
	}))
	var req api.StorageSource
	req.ForcePathStyle = ptr.To(true)
	add := clientCommand(client, "add <name>", "Register an external S3 source", cobra.ExactArgs(1), func(cmd *cobra.Command, c *heph.Client, args []string) error {
		input := req
		input.Name = args[0]
		out, err := c.AddStorageSource(cmd.Context(), input)
		if err != nil {
			return err
		}
		if *asJSON {
			return printJSON(cmd.OutOrStdout(), out)
		}
		_, err = fmt.Fprintln(cmd.OutOrStdout(), out.Name)
		return err
	})
	flags := add.Flags()
	flags.StringVar(&req.Endpoint, "endpoint", "", "S3 API origin")
	flags.StringVar(&req.Bucket, "bucket", "", "S3 bucket")
	flags.StringVar(&req.Region, "region", "us-east-1", "S3 region")
	flags.StringVar(&req.Prefix, "prefix", "", "base object prefix")
	flags.StringVar(&req.SecretName, "secret", "", "tenant vault secret name")
	flags.BoolVar(req.ForcePathStyle, "force-path-style", true, "use path-style bucket URLs")
	for _, flag := range []string{"endpoint", "bucket", "secret"} {
		_ = add.MarkFlagRequired(flag)
	}
	root.AddCommand(add)
	return root
}

func directTransfer(ctx context.Context, c *heph.Client, method, key string, input io.Reader, size int64) (*http.Response, error) {
	signed, err := c.PresignData(ctx, key, method == http.MethodPut)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, method, signed.URL, input)
	if err != nil {
		return nil, errors.New("invalid presigned URL")
	}
	req.ContentLength = size
	for name, values := range signed.Headers {
		req.Header[name] = values
	}
	response, err := storage.DirectHTTP.Do(req)
	if err != nil {
		return nil, fmt.Errorf("S3 transfer failed for %q", key)
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		response.Body.Close()
		return nil, fmt.Errorf("S3 transfer for %q returned %s", key, response.Status)
	}
	return response, nil
}

func uploadData(ctx context.Context, c *heph.Client, local, remote string) (api.DataUsage, error) {
	var out api.DataUsage
	prefix, err := storage.Relative(remote)
	if err != nil {
		return out, err
	}
	info, err := os.Lstat(local)
	if err != nil {
		return out, err
	}
	err = filepath.WalkDir(local, func(filename string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		if !entry.Type().IsRegular() {
			return fmt.Errorf("%q is not a regular file", filename)
		}
		key := prefix
		if info.IsDir() {
			rel, err := filepath.Rel(local, filename)
			if err != nil {
				return err
			}
			if _, err := storage.Relative(filepath.ToSlash(rel)); err != nil {
				return err
			}
			key = path.Join(prefix, filepath.ToSlash(rel))
		} else if prefix == "" || strings.HasSuffix(remote, "/") {
			key = path.Join(prefix, filepath.Base(local))
		}
		file, err := os.Open(filename)
		if err != nil {
			return err
		}
		defer file.Close()
		stat, err := file.Stat()
		if err != nil {
			return err
		}
		if !stat.Mode().IsRegular() {
			return fmt.Errorf("%q is not a regular file", filename)
		}
		var input io.Reader = file
		if stat.Size() == 0 {
			input = http.NoBody
		}
		response, err := directTransfer(ctx, c, http.MethodPut, key, input, stat.Size())
		if err != nil {
			return err
		}
		response.Body.Close()
		out.ObjectCount++
		out.TotalBytes += stat.Size()
		return nil
	})
	return out, err
}

func downloadData(ctx context.Context, c *heph.Client, remote, local string) (api.DataUsage, error) {
	var out api.DataUsage
	key, err := storage.Relative(remote)
	if err != nil {
		return out, err
	}
	list, err := c.ListData(ctx, remote, true)
	if err != nil {
		return out, err
	}
	var objects []api.DataObject
	for _, obj := range list.Objects {
		if obj.Path == key && !strings.HasSuffix(remote, "/") {
			objects = []api.DataObject{obj}
			break
		}
	}
	if len(objects) == 1 {
		if stat, err := os.Stat(local); err == nil && stat.IsDir() {
			local = filepath.Join(local, path.Base(key))
		}
		size, err := downloadFile(ctx, c, key, local)
		if err != nil {
			return out, err
		}
		return api.DataUsage{ObjectCount: 1, TotalBytes: size}, nil
	}
	if len(list.Objects) == 0 {
		return out, errors.New("object or prefix unavailable")
	}
	if err := os.MkdirAll(local, 0755); err != nil {
		return out, err
	}
	root, err := os.OpenRoot(local)
	if err != nil {
		return out, err
	}
	defer root.Close()
	for _, obj := range list.Objects {
		rel := obj.Path
		if key != "" {
			var ok bool
			rel, ok = strings.CutPrefix(obj.Path, key+"/")
			if !ok {
				continue
			}
		}
		size, err := downloadTreeFile(ctx, c, root, obj.Path, rel)
		if err != nil {
			return out, err
		}
		out.ObjectCount++
		out.TotalBytes += size
	}
	return out, nil
}

func downloadFile(ctx context.Context, c *heph.Client, key, local string) (int64, error) {
	res, err := directTransfer(ctx, c, http.MethodGet, key, nil, 0)
	if err != nil {
		return 0, err
	}
	defer res.Body.Close()
	tmp, err := os.CreateTemp(filepath.Dir(local), ".heph-download-*")
	if err != nil {
		return 0, err
	}
	defer os.Remove(tmp.Name())
	size, err := io.Copy(tmp, res.Body)
	if err := errors.Join(err, tmp.Close()); err != nil {
		return size, err
	}
	return size, os.Rename(tmp.Name(), local)
}

func downloadTreeFile(ctx context.Context, c *heph.Client, root *os.Root, key, relative string) (int64, error) {
	rel, err := storage.Relative(relative)
	local, localErr := filepath.Localize(rel)
	if err != nil || localErr != nil || rel == "" || rel != relative {
		return 0, errors.New("invalid local download path")
	}
	dir := ""
	for _, part := range strings.Split(path.Dir(rel), "/") {
		if part == "." {
			continue
		}
		dir = filepath.Join(dir, part)
		if err := root.Mkdir(dir, 0755); err != nil && !errors.Is(err, fs.ErrExist) {
			return 0, err
		}
	}
	res, err := directTransfer(ctx, c, http.MethodGet, key, nil, 0)
	if err != nil {
		return 0, err
	}
	defer res.Body.Close()
	out, err := root.OpenFile(local, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0644)
	if err != nil {
		return 0, err
	}
	size, err := io.Copy(out, res.Body)
	return size, errors.Join(err, out.Close())
}
