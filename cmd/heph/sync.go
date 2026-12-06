package main

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"path/filepath"
	"slices"
	"strings"
	"time"

	heph "github.com/Bayes-Cluster/Next-Hephaestus/internal/client"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/workspacesync"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	"github.com/fsnotify/fsnotify"
	"github.com/spf13/cobra"
)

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
			workspace, err := workspacesync.OpenSource(ctx, local)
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
			var baseline map[string]workspacesync.FileStamp
			uploaded := make(map[string]bool)
			upload := func() error {
				if watcher != nil {
					if err := watchDirectories(ctx, workspace, watcher); err != nil {
						return err
					}
				}
				archive, current, count, err := workspace.Changes(ctx, baseline)
				if err != nil {
					return err
				}
				var deletes []string
				if deleteFiles {
					deletes, err = deletedFiles(ctx, workspace, uploaded, current)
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
					err := upload()
					if err == nil {
						continue
					}
					if !syncTransient(err) || ctx.Err() != nil {
						// Permanent errors end the watch: the error prints once, from main.
						return err
					}
					fmt.Fprintln(cmd.ErrOrStderr(), "Workspace sync:", err)
					schedule(time.Second)
				}
			}
		}}
	cmd.Flags().StringVar(&dest, "dest", "/workspace", "DevPod workspace destination")
	cmd.Flags().BoolVar(&watch, "watch", false, "upload new and modified files as they change")
	cmd.Flags().BoolVar(&deleteFiles, "delete", false, "with --watch, remove previously uploaded paths from the DevPod when deleted locally")
	return cmd
}

// syncTransient reports whether an upload error is worth retrying in --watch: the server's
// transient codes, a proxy's 502 or 503 without an API error body, or a connection-level
// transport failure such as a server restart. A credential failure surfaces as a plain error
// and ends the watch; main prints it once.
func syncTransient(err error) bool {
	var apiErr api.Error
	if errors.As(err, &apiErr) {
		switch apiErr.Code {
		case "BAD_GATEWAY", "UNAVAILABLE", "NOT_READY":
			return true
		}
		return false
	}
	// A proxy's rejection without an API error body is the gateway, not the watch.
	if status, ok := proxyStatus(err); ok && (status == 502 || status == 503) {
		return true
	}
	var opErr *net.OpError
	return errors.As(err, &opErr) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)
}

// proxyStatus reads the status out of the client's code-less "server returned HTTP …" errors.
func proxyStatus(err error) (int, bool) {
	if err == nil {
		return 0, false
	}
	message := err.Error()
	prefix := "server returned HTTP "
	at := strings.Index(message, prefix)
	if at < 0 {
		return 0, false
	}
	rest := message[at+len(prefix):]
	if strings.HasPrefix(rest, "502 ") {
		return 502, true
	}
	if strings.HasPrefix(rest, "503 ") {
		return 503, true
	}
	return 0, false
}

// syncDevPodWorkspace uploads the current directory as `heph sync` does without --watch. The
// summary goes to stderr because stdout carries the output of the command that follows.
func syncDevPodWorkspace(cmd *cobra.Command, c *heph.Client, name, dest string) error {
	count, err := c.SyncWorkspace(cmd.Context(), name, dest, ".")
	if err != nil {
		return err
	}
	if count > 0 && !jsonEnabled(cmd) {
		_, err = fmt.Fprintf(cmd.ErrOrStderr(), "Synced %d files\n", count)
	}
	return err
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

func watchDirectories(ctx context.Context, s *workspacesync.Source, watcher *fsnotify.Watcher) error {
	var dirs []string
	var paths bytes.Buffer
	err := fs.WalkDir(s.Root().FS(), ".", func(name string, entry fs.DirEntry, err error) error {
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
	ignored, err := s.IgnoredPaths(ctx, &paths)
	if err != nil {
		return err
	}
	wanted := make(map[string]bool)
	for _, name := range dirs {
		if ignored[name] {
			continue
		}
		path := filepath.Join(s.Root().Name(), filepath.FromSlash(name))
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
		path := filepath.Join(s.Root().Name(), filepath.FromSlash(name))
		if wanted[path] {
			if err := watcher.Add(path); err != nil {
				return fmt.Errorf("watch directory %q: %w", name, err)
			}
		}
	}
	return nil
}

func deletedFiles(ctx context.Context, s *workspacesync.Source, uploaded map[string]bool, current map[string]workspacesync.FileStamp) ([]string, error) {
	var deletes []string
	var paths bytes.Buffer
	for name := range uploaded {
		if _, ok := current[name]; ok {
			continue
		}
		if _, err := s.Root().Lstat(name); errors.Is(err, fs.ErrNotExist) {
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
	ignored, err := s.IgnoredPaths(ctx, &paths)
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
