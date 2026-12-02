package workspacesync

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
)

type Source struct {
	root    *os.Root
	gitArgs []string
	gitTemp string
}

func OpenSource(ctx context.Context, dir string) (*Source, error) {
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
	source := &Source{root: root, gitArgs: []string{"-C", absolute}}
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

func (s *Source) Close() {
	_ = s.root.Close()
	if s.gitTemp != "" {
		_ = os.RemoveAll(s.gitTemp)
	}
}

type FileStamp struct {
	Size     int64
	Mode     fs.FileMode
	Modified time.Time
}

func fileStamp(info fs.FileInfo) FileStamp {
	return FileStamp{Size: info.Size(), Mode: info.Mode(), Modified: info.ModTime()}
}

func (s *Source) Changes(ctx context.Context, baseline map[string]FileStamp) ([]byte, map[string]FileStamp, int, error) {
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
	skip, err := s.IgnoredPaths(ctx, &paths)
	if err != nil {
		return nil, nil, 0, err
	}
	current := make(map[string]FileStamp)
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
		if stamp.Size > MaxFileBytes {
			return nil, nil, 0, fmt.Errorf("file %q exceeds the %d-byte sync limit", name, MaxFileBytes)
		}
		if count >= MaxFiles || int64(archive.Len())+stamp.Size > MaxArchiveBytes {
			return nil, nil, 0, fmt.Errorf("sync upload exceeds %d files or %d bytes", MaxFiles, MaxArchiveBytes)
		}
		if err := s.writeFile(writer, name, info); err != nil {
			return nil, nil, 0, err
		}
		count++
	}
	if err := writer.Close(); err != nil {
		return nil, nil, 0, err
	}
	if archive.Len() > MaxArchiveBytes {
		return nil, nil, 0, fmt.Errorf("sync upload exceeds %d bytes", MaxArchiveBytes)
	}
	return archive.Bytes(), current, count, nil
}

func (s *Source) IgnoredPaths(ctx context.Context, paths io.Reader) (map[string]bool, error) {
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

func (s *Source) writeFile(writer *tar.Writer, name string, info fs.FileInfo) error {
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

func (s *Source) Root() *os.Root { return s.root }
