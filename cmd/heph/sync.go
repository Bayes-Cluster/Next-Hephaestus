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
	"slices"
	"strings"
	"time"

	heph "github.com/Bayes-Cluster/Next-Hephaestus/internal/client"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/workspacesync"
	"github.com/fsnotify/fsnotify"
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
	skip, err := s.ignoredPaths(ctx, &paths)
	if err != nil {
		return nil, nil, 0, err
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

func (s *syncSource) ignoredPaths(ctx context.Context, paths io.Reader) (map[string]bool, error) {
	args := append(s.gitArgs[:len(s.gitArgs):len(s.gitArgs)], "check-ignore", "--no-index", "--stdin", "-z")
	git := exec.CommandContext(ctx, "git", args...)
	git.Stdin = paths
	ignored, err := git.Output()
	var exit *exec.ExitError
	if err != nil && (!errors.As(err, &exit) || exit.ExitCode() != 1) {
		if exit != nil {
			err = fmt.Errorf("%w: %s", err, exit.Stderr)
		}
		return nil, fmt.Errorf("read Git ignore rules: %w", err)
	}
	skip := map[string]bool{}
	for name := range strings.SplitSeq(string(ignored), "\x00") {
		skip[name] = true
	}
	return skip, nil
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
	var deleteFiles bool
	cmd := &cobra.Command{Use: "sync devpod [local_dir]", Short: "Upload local workspace files to a DevPod", Args: cobra.RangeArgs(1, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			if deleteFiles && !watch {
				return fmt.Errorf("--delete requires --watch")
			}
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
			var watcher *fsnotify.Watcher
			if watch {
				watcher, err = fsnotify.NewWatcher()
				if err != nil {
					return err
				}
				defer watcher.Close()
			}
			c, err := client()
			if err != nil {
				return err
			}
			var baseline map[string]syncFileStamp
			uploaded := make(map[string]bool)
			upload := func() error {
				if watcher != nil {
					if err := workspace.watchDirectories(ctx, watcher); err != nil {
						return err
					}
				}
				archive, current, count, err := workspace.changes(ctx, baseline)
				if err != nil {
					return err
				}
				var deletes []string
				if deleteFiles {
					deletes, err = workspace.deletedFiles(ctx, uploaded, current)
					if err != nil {
						return err
					}
					if len(deletes) > 0 {
						archive, err = appendDeletions(archive, count, deletes)
						if err != nil {
							return err
						}
					}
				}
				if count > 0 || len(deletes) > 0 {
					if err := c.SyncDevPod(ctx, args[0], dest, bytes.NewReader(archive)); err != nil {
						return err
					}
					if !jsonEnabled(cmd) {
						fmt.Fprintf(cmd.OutOrStdout(), "Synced %d files, deleted %d\n", count, len(deletes))
					}
				}
				if deleteFiles {
					for name := range current {
						uploaded[name] = true
					}
				}
				for _, name := range deletes {
					delete(uploaded, name)
				}
				baseline = current
				if jsonEnabled(cmd) && (!watch || count > 0 || len(deletes) > 0) {
					return printJSON(cmd.OutOrStdout(), map[string]int{"synced": count, "deleted": len(deletes)})
				}
				return nil
			}
			var events <-chan struct{}
			var watchErrors <-chan error
			if watcher != nil {
				watchCtx, cancel := context.WithCancel(ctx)
				defer cancel()
				events, watchErrors = syncWatchEvents(watchCtx, watcher)
			}
			if err := upload(); err != nil {
				return err
			}
			if !watch {
				return nil
			}
			timer := time.NewTimer(time.Hour)
			timer.Stop()
			defer timer.Stop()
			var pending <-chan time.Time
			schedule := func(delay time.Duration) {
				timer.Reset(delay)
				pending = timer.C
			}
			for {
				select {
				case <-ctx.Done():
					return nil
				case <-events:
					if pending == nil {
						schedule(150 * time.Millisecond)
					}
				case err := <-watchErrors:
					return err
				case <-pending:
					pending = nil
					if err := upload(); err != nil && ctx.Err() == nil {
						fmt.Fprintln(cmd.ErrOrStderr(), "Workspace sync:", err)
						schedule(time.Second)
					}
				}
			}
		}}
	cmd.Flags().StringVar(&dest, "dest", "/workspace", "DevPod workspace destination")
	cmd.Flags().BoolVar(&watch, "watch", false, "upload new and modified files as they change")
	cmd.Flags().BoolVar(&deleteFiles, "delete", false, "with --watch, remove previously uploaded paths from the DevPod when deleted locally")
	return cmd
}

func syncWatchEvents(ctx context.Context, watcher *fsnotify.Watcher) (<-chan struct{}, <-chan error) {
	events := make(chan struct{}, 1)
	failures := make(chan error, 1)
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case event, ok := <-watcher.Events:
				if !ok {
					failures <- errors.New("workspace watcher closed")
					return
				}
				if strings.EqualFold(filepath.Base(event.Name), ".git") {
					continue
				}
			case err, ok := <-watcher.Errors:
				if !ok {
					failures <- errors.New("workspace watcher closed")
					return
				}
				if !errors.Is(err, fsnotify.ErrEventOverflow) {
					failures <- fmt.Errorf("watch workspace: %w", err)
					return
				}
			}
			select {
			case events <- struct{}{}:
			default:
			}
		}
	}()
	return events, failures
}

func (s *syncSource) watchDirectories(ctx context.Context, watcher *fsnotify.Watcher) error {
	var dirs []string
	var paths bytes.Buffer
	err := fs.WalkDir(s.root.FS(), ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil || !entry.IsDir() {
			return err
		}
		if strings.EqualFold(entry.Name(), ".git") {
			return fs.SkipDir
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		dirs = append(dirs, name)
		if name != "." {
			paths.WriteString(name)
			paths.WriteByte(0)
		}
		return nil
	})
	if err != nil {
		return err
	}
	ignored, err := s.ignoredPaths(ctx, &paths)
	if err != nil {
		return err
	}
	wanted := make(map[string]bool)
	for _, name := range dirs {
		if ignored[name] {
			continue
		}
		path := filepath.Join(s.root.Name(), filepath.FromSlash(name))
		wanted[path] = true
	}
	for _, path := range watcher.WatchList() {
		if !wanted[path] {
			if err := watcher.Remove(path); err != nil && !errors.Is(err, fsnotify.ErrNonExistentWatch) {
				return fmt.Errorf("unwatch directory %q: %w", path, err)
			}
		}
	}
	for _, name := range dirs {
		path := filepath.Join(s.root.Name(), filepath.FromSlash(name))
		if wanted[path] {
			if err := watcher.Add(path); err != nil {
				return fmt.Errorf("watch directory %q: %w", name, err)
			}
		}
	}
	return nil
}

func (s *syncSource) deletedFiles(ctx context.Context, uploaded map[string]bool, current map[string]syncFileStamp) ([]string, error) {
	var deletes []string
	var paths bytes.Buffer
	for name := range uploaded {
		if _, ok := current[name]; ok {
			continue
		}
		if _, err := s.root.Lstat(name); errors.Is(err, fs.ErrNotExist) {
			deletes = append(deletes, name)
			paths.WriteString(name)
			paths.WriteByte(0)
		} else if err != nil {
			return nil, err
		}
	}
	if len(deletes) == 0 {
		return nil, nil
	}
	ignored, err := s.ignoredPaths(ctx, &paths)
	if err != nil {
		return nil, err
	}
	deletes = slices.DeleteFunc(deletes, func(name string) bool { return ignored[name] })
	slices.Sort(deletes)
	return deletes, nil
}

func appendDeletions(archive []byte, count int, deletes []string) ([]byte, error) {
	if count+len(deletes) > workspacesync.MaxFiles {
		return nil, fmt.Errorf("sync exceeds %d paths", workspacesync.MaxFiles)
	}
	// A freshly closed archive/tar.Writer adds two 512-byte end blocks.
	buf := bytes.NewBuffer(archive[:len(archive)-1024])
	writer := tar.NewWriter(buf)
	for _, name := range deletes {
		if err := writer.WriteHeader(&tar.Header{Name: name, Typeflag: workspacesync.TypeDelete}); err != nil {
			return nil, err
		}
	}
	if err := writer.Close(); err != nil {
		return nil, err
	}
	if buf.Len() > workspacesync.MaxArchiveBytes {
		return nil, fmt.Errorf("sync upload exceeds %d bytes", workspacesync.MaxArchiveBytes)
	}
	return buf.Bytes(), nil
}
