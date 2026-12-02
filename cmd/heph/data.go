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
	"sync"
	"time"

	heph "github.com/Bayes-Cluster/Next-Hephaestus/internal/client"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/storage"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	"github.com/spf13/cobra"
	"golang.org/x/sync/errgroup"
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
	var recursive bool
	root := &cobra.Command{Use: "data", Short: "Manage tenant object storage and exports"}
	for _, mode := range []string{"ls", "du"} {
		var nested bool
		read := clientCommand(client, mode+" [path]", "Read tenant object storage", cobra.MaximumNArgs(1), func(cmd *cobra.Command, c *heph.Client, args []string) error {
			prefix := ""
			if len(args) == 1 {
				prefix = args[0]
			}
			list, err := c.ListData(cmd.Context(), prefix, nested)
			if err != nil {
				return err
			}
			if mode == "du" {
				return printOutput(cmd, list.DataUsage)
			}
			return printOutput(cmd, list)
		})
		read.Flags().BoolVar(&nested, "recursive", false, "include objects below the prefix")
		root.AddCommand(read)
	}
	rm := clientCommand(client, "rm <path>", "Delete an object or prefix", cobra.ExactArgs(1), func(cmd *cobra.Command, c *heph.Client, args []string) error {
		return printDeletion(cmd, "path", args[0], c.DeleteData(cmd.Context(), args[0], recursive))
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
			usage, err := run(cmd.Context(), c, args[0], args[1], cmd.ErrOrStderr())
			if err != nil {
				return err
			}
			return printOutput(cmd, usage)
		}))
	}
	var req api.ExportRequest
	export := clientCommand(client, "export", "Queue a durable S3 export", cobra.NoArgs, func(cmd *cobra.Command, c *heph.Client, _ []string) error {
		item, err := c.ExportData(cmd.Context(), req)
		if err != nil {
			return err
		}
		return printOutput(cmd, item)
	})
	export.Flags().StringVar(&req.From, "from", "", "workspace:/path or vol:<name>:/path")
	export.Flags().StringVar(&req.To, "to", "", "s3://prefix or ext-s3://source/prefix")
	_ = export.MarkFlagRequired("from")
	_ = export.MarkFlagRequired("to")
	root.AddCommand(clientCommand(client, "export-get <id>", "Show an export by ID", cobra.ExactArgs(1), func(cmd *cobra.Command, c *heph.Client, args []string) error {
		item, err := c.GetExport(cmd.Context(), args[0])
		if err != nil {
			return err
		}
		return printOutput(cmd, item)
	}))
	root.AddCommand(export, clientCommand(client, "exports", "List durable exports", cobra.NoArgs, func(cmd *cobra.Command, c *heph.Client, _ []string) error {
		items, err := c.ListExports(cmd.Context())
		if err != nil {
			return err
		}
		return printOutput(cmd, items)
	}), clientCommand(client, "export-retry <id>", "Retry a failed export", cobra.ExactArgs(1), func(cmd *cobra.Command, c *heph.Client, args []string) error {
		item, err := c.RetryExport(cmd.Context(), args[0])
		if err != nil {
			return err
		}
		return printOutput(cmd, item)
	}), sourceCommand(client))
	return root
}

func sourceCommand(client commandClient) *cobra.Command {
	root := &cobra.Command{Use: "source", Short: "Manage external S3 sources"}
	root.AddCommand(clientCommand(client, "list", "List external S3 sources", cobra.NoArgs, func(cmd *cobra.Command, c *heph.Client, _ []string) error {
		items, err := c.ListStorageSources(cmd.Context())
		if err != nil {
			return err
		}
		return printOutput(cmd, items)
	}), clientCommand(client, "delete <name>", "Delete an external S3 source", cobra.ExactArgs(1), func(cmd *cobra.Command, c *heph.Client, args []string) error {
		return printDeletion(cmd, "name", args[0], c.DeleteStorageSource(cmd.Context(), args[0]))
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
		return printOutput(cmd, out)
	})
	flags := add.Flags()
	flags.StringVar(&req.Endpoint, "endpoint", "", "S3 API origin")
	flags.StringVar(&req.Bucket, "bucket", "", "S3 bucket")
	flags.StringVar(&req.Region, "region", "us-east-1", "S3 region")
	flags.StringVar(&req.Prefix, "prefix", "", "base object prefix")
	flags.StringVar(&req.SecretName, "secret", "", "tenant vault secret with ACCESS_KEY_ID and SECRET_ACCESS_KEY")
	flags.BoolVar(req.ForcePathStyle, "force-path-style", true, "use path-style bucket URLs")
	for _, flag := range []string{"endpoint", "bucket", "secret"} {
		_ = add.MarkFlagRequired(flag)
	}
	root.AddCommand(add)
	return root
}

type transientTransferError struct{ error }

type transferBatch struct {
	group    *errgroup.Group
	ctx      context.Context
	mu       sync.Mutex
	usage    api.DataUsage
	progress io.Writer
}

func newTransferBatch(ctx context.Context, progress io.Writer) *transferBatch {
	group, ctx := errgroup.WithContext(ctx)
	group.SetLimit(4)
	return &transferBatch{group: group, ctx: ctx, progress: progress}
}

func (b *transferBatch) add(key string, transfer func(context.Context) (int64, error)) {
	b.group.Go(func() error {
		size, err := retryTransfer(b.ctx, transfer)
		if err != nil {
			return err
		}
		b.mu.Lock()
		defer b.mu.Unlock()
		b.usage.ObjectCount++
		b.usage.TotalBytes += size
		fmt.Fprintf(b.progress, "Transferred %q (%d bytes, %d files complete)\n", key, size, b.usage.ObjectCount)
		return nil
	})
}

func retryTransfer(ctx context.Context, transfer func(context.Context) (int64, error)) (int64, error) {
	for attempt := range 3 {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		size, err := transfer(ctx)
		var transient transientTransferError
		if attempt == 2 || !errors.As(err, &transient) {
			return size, err
		}
		timer := time.NewTimer(time.Duration(1<<attempt) * 200 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return 0, ctx.Err()
		case <-timer.C:
		}
	}
	panic("unreachable")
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
		return nil, transientTransferError{fmt.Errorf("S3 transfer failed for %q", key)}
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		response.Body.Close()
		err := fmt.Errorf("S3 transfer for %q returned %s", key, response.Status)
		if response.StatusCode == 408 || response.StatusCode == 429 || response.StatusCode >= 500 {
			return nil, transientTransferError{err}
		}
		return nil, err
	}
	return response, nil
}

func uploadData(ctx context.Context, c *heph.Client, local, remote string, progress io.Writer) (api.DataUsage, error) {
	var out api.DataUsage
	prefix, err := storage.Relative(remote)
	if err != nil {
		return out, err
	}
	info, err := os.Lstat(local)
	if err != nil {
		return out, err
	}
	batch := newTransferBatch(ctx, progress)
	err = filepath.WalkDir(local, func(filename string, entry fs.DirEntry, err error) error {
		if batch.ctx.Err() != nil {
			return batch.ctx.Err()
		}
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
		batch.add(key, func(ctx context.Context) (int64, error) {
			file, err := os.Open(filename)
			if err != nil {
				return 0, err
			}
			defer file.Close()
			stat, err := file.Stat()
			if err != nil {
				return 0, err
			}
			if !stat.Mode().IsRegular() {
				return 0, fmt.Errorf("%q is not a regular file", filename)
			}
			var input io.Reader = file
			if stat.Size() == 0 {
				input = http.NoBody
			}
			response, err := directTransfer(ctx, c, http.MethodPut, key, input, stat.Size())
			if err != nil {
				return 0, err
			}
			response.Body.Close()
			return stat.Size(), nil
		})
		return nil
	})
	if transferErr := batch.group.Wait(); transferErr != nil {
		return batch.usage, transferErr
	}
	return batch.usage, err
}

func downloadData(ctx context.Context, c *heph.Client, remote, local string, progress io.Writer) (api.DataUsage, error) {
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
		batch := newTransferBatch(ctx, progress)
		batch.add(key, func(ctx context.Context) (int64, error) { return downloadFile(ctx, c, key, local) })
		err := batch.group.Wait()
		return batch.usage, err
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
	batch := newTransferBatch(ctx, progress)
	for _, obj := range list.Objects {
		if batch.ctx.Err() != nil {
			break
		}
		rel := obj.Path
		if key != "" {
			var ok bool
			rel, ok = strings.CutPrefix(obj.Path, key+"/")
			if !ok {
				continue
			}
		}
		batch.add(obj.Path, func(ctx context.Context) (int64, error) {
			return downloadTreeFile(ctx, c, root, obj.Path, rel)
		})
	}
	err = batch.group.Wait()
	if err == nil {
		err = ctx.Err()
	}
	return batch.usage, err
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
	if errors.Is(err, io.ErrUnexpectedEOF) {
		err = transientTransferError{err}
	}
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
	tmp, err := os.CreateTemp("", "heph-download-*")
	if err != nil {
		return 0, err
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()
	size, err := io.Copy(tmp, res.Body)
	if errors.Is(err, io.ErrUnexpectedEOF) {
		return size, transientTransferError{err}
	}
	if err != nil {
		return size, err
	}
	if _, err := tmp.Seek(0, io.SeekStart); err != nil {
		return size, err
	}
	out, err := root.OpenFile(local, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0644)
	if err != nil {
		return size, err
	}
	_, err = io.Copy(out, tmp)
	return size, errors.Join(err, out.Close())
}
