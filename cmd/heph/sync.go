package main

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	heph "github.com/Bayes-Cluster/Next-Hephaestus/internal/client"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/workspacesync"
	"github.com/spf13/cobra"
)

type syncSource struct {
	root    *os.Root
	gitArgs []string
	gitTemp string
}

func openSyncSource(ctx context.Context, dir string) (*syncSource, error) {
	absolute, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	absolute, err = filepath.EvalSymlinks(absolute)
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(absolute)
	if err != nil {
		return nil, err
	}
	source := &syncSource{root: root, gitArgs: []string{"-C", absolute}}
	if err := exec.CommandContext(ctx, "git", "-C", absolute, "rev-parse", "--show-toplevel").Run(); err != nil {
		tmp, err := os.MkdirTemp("", "heph-sync-git-")
		if err != nil {
			source.Close()
			return nil, err
		}
		source.gitTemp = tmp
		init := exec.CommandContext(ctx, "git", "init", "--bare", "--quiet", "--template=", tmp)
		if output, err := init.CombinedOutput(); err != nil {
			source.Close()
			return nil, fmt.Errorf("prepare Git ignore rules: %w: %s", err, output)
		}
		source.gitArgs = append(source.gitArgs, "--git-dir="+tmp, "--work-tree="+absolute)
	}
	return source, nil
}

func (s *syncSource) Close() {
	_ = s.root.Close()
	if s.gitTemp != "" {
		_ = os.RemoveAll(s.gitTemp)
	}
}

type syncFileStamp struct {
	Size     int64
	Mode     fs.FileMode
	Modified time.Time
}

func fileStamp(info fs.FileInfo) syncFileStamp {
	return syncFileStamp{Size: info.Size(), Mode: info.Mode(), Modified: info.ModTime()}
}

func (s *syncSource) changes(ctx context.Context, baseline map[string]syncFileStamp) ([]byte, map[string]syncFileStamp, int, error) {
	var names []string
	var paths bytes.Buffer
	err := fs.WalkDir(s.root.FS(), ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if strings.EqualFold(entry.Name(), ".git") {
			if entry.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if entry.Type().IsRegular() {
			names = append(names, name)
			paths.WriteString(name)
			paths.WriteByte(0)
		}
		return nil
	})
	if err != nil {
		return nil, nil, 0, err
	}
	args := append(s.gitArgs[:len(s.gitArgs):len(s.gitArgs)], "check-ignore", "--no-index", "--stdin", "-z")
	git := exec.CommandContext(ctx, "git", args...)
	git.Stdin = &paths
	ignored, err := git.Output()
	var exit *exec.ExitError
	if err != nil && (!errors.As(err, &exit) || exit.ExitCode() != 1) {
		if exit != nil {
			err = fmt.Errorf("%w: %s", err, exit.Stderr)
		}
		return nil, nil, 0, fmt.Errorf("read Git ignore rules: %w", err)
	}
	skip := map[string]bool{}
	for name := range strings.SplitSeq(string(ignored), "\x00") {
		skip[name] = true
	}
	current := make(map[string]syncFileStamp)
	var archive bytes.Buffer
	writer := tar.NewWriter(&archive)
	count := 0
	for _, name := range names {
		if skip[name] {
			continue
		}
		if err := ctx.Err(); err != nil {
			return nil, nil, 0, err
		}
		info, err := s.root.Lstat(name)
		if err != nil {
			return nil, nil, 0, err
		}
		if !info.Mode().IsRegular() {
			continue
		}
		stamp := fileStamp(info)
		current[name] = stamp
		if previous, ok := baseline[name]; ok && stamp == previous {
			continue
		}
		if stamp.Size > workspacesync.MaxFileBytes {
			return nil, nil, 0, fmt.Errorf("file %q exceeds the %d-byte sync limit", name, workspacesync.MaxFileBytes)
		}
		if count >= workspacesync.MaxFiles || int64(archive.Len())+stamp.Size > workspacesync.MaxArchiveBytes {
			return nil, nil, 0, fmt.Errorf("sync upload exceeds %d files or %d bytes", workspacesync.MaxFiles, workspacesync.MaxArchiveBytes)
		}
		if err := s.writeFile(writer, name, info); err != nil {
			return nil, nil, 0, err
		}
		count++
	}
	if err := writer.Close(); err != nil {
		return nil, nil, 0, err
	}
	if archive.Len() > workspacesync.MaxArchiveBytes {
		return nil, nil, 0, fmt.Errorf("sync upload exceeds %d bytes", workspacesync.MaxArchiveBytes)
	}
	return archive.Bytes(), current, count, nil
}

func (s *syncSource) writeFile(writer *tar.Writer, name string, info fs.FileInfo) error {
	file, err := s.root.Open(name)
	if err != nil {
		return err
	}
	defer file.Close()
	checkFile := func() error {
		current, err := file.Stat()
		if err != nil {
			return err
		}
		if !os.SameFile(info, current) || fileStamp(info) != fileStamp(current) {
			return fmt.Errorf("file changed during sync: %s", name)
		}
		return nil
	}
	if err := checkFile(); err != nil {
		return err
	}
	if err := writer.WriteHeader(&tar.Header{Name: name, Mode: int64(info.Mode().Perm()), Size: info.Size()}); err != nil {
		return err
	}
	if _, err := io.CopyN(writer, file, info.Size()); err != nil {
		return err
	}
	return checkFile()
}

func syncCommand(client func() (*heph.Client, error)) *cobra.Command {
	var dest string
	var watch bool
	cmd := &cobra.Command{Use: "sync devpod [local_dir]", Short: "Upload local workspace files to a DevPod", Args: cobra.RangeArgs(1, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			if _, err := workspacesync.Destination(dest); err != nil {
				return err
			}
			local := "."
			if len(args) == 2 {
				local = args[1]
			}
			workspace, err := openSyncSource(ctx, local)
			if err != nil {
				return err
			}
			defer workspace.Close()
			c, err := client()
			if err != nil {
				return err
			}
			var baseline map[string]syncFileStamp
			upload := func() error {
				archive, current, count, err := workspace.changes(ctx, baseline)
				if err != nil {
					return err
				}
				if count > 0 {
					if err := c.SyncDevPod(ctx, args[0], dest, bytes.NewReader(archive)); err != nil {
						return err
					}
					fmt.Fprintf(cmd.OutOrStdout(), "Synced %d files\n", count)
				}
				baseline = current
				return nil
			}
			if err := upload(); err != nil {
				return err
			}
			if !watch {
				return nil
			}
			ticker := time.NewTicker(time.Second)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return nil
				case <-ticker.C:
					if err := upload(); err != nil && ctx.Err() == nil {
						fmt.Fprintln(cmd.ErrOrStderr(), "Workspace sync:", err)
					}
				}
			}
		}}
	cmd.Flags().StringVar(&dest, "dest", "/workspace", "DevPod workspace destination")
	cmd.Flags().BoolVar(&watch, "watch", false, "upload new and modified files as they change")
	return cmd
}
