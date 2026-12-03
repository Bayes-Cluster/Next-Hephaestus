package main

import (
	"archive/tar"
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"

	heph "github.com/Bayes-Cluster/Next-Hephaestus/internal/client"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	"github.com/spf13/cobra"
)

const devPodCopyMaxBytes = 128 << 10

// Pin the physical parent as the working directory before opening the file.
// Keep tar's default behavior of archiving symlinks as links.
const devPodCopyScript = `
cd -P "$1"
if [ "$PWD" != "$1" ] || [ -L "./$2" ] || [ ! -f "./$2" ]; then
  echo "source must be a regular file under /workspace without symlinks" >&2
  exit 1
fi
stage=$(mktemp -d "${TMPDIR:-/tmp}/heph-cp.XXXXXXXX")
trap 'rm -rf -- "$stage"' 0
trap 'exit 1' HUP INT TERM
# File-size limits use 512- or 1024-byte blocks depending on the shell.
if ! (ulimit -f 320 && exec tar --no-recursion -cf - -- "$2") > "$stage/archive"; then
  echo "could not create bounded archive; use Artifact / S3 for larger files" >&2
  exit 1
fi
if ! base64 < "$stage/archive"; then
  echo "could not encode archive" >&2
  exit 1
fi
`

func devPodCopyArgs(source string) []string {
	return []string{"/bin/sh", "-eu", "-c", devPodCopyScript, "heph-cp", path.Dir(source), path.Base(source)}
}

func devPodCopyCommand(client func() (*heph.Client, error)) *cobra.Command {
	var force bool
	cmd := &cobra.Command{
		Use:   "cp name:/workspace/path local_path",
		Short: "Copy a regular file (up to 128 KiB) from a DevPod",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			name, source, ok := strings.Cut(args[0], ":")
			if !ok || name == "" || !strings.HasPrefix(source, "/workspace/") ||
				path.Clean(source) != source || strings.ContainsRune(source, 0) {
				return fmt.Errorf("expected name:/workspace/path without traversal")
			}
			base := path.Base(source)
			c, err := client()
			if err != nil {
				return err
			}
			out, err := c.ExecDevPod(cmd.Context(), name, api.DevPodExecRequest{
				Command:        devPodCopyArgs(source),
				MaxOutputBytes: api.MaxDevPodExecOutputBytes,
			})
			if err != nil {
				return err
			}
			if out.TimedOut {
				return fmt.Errorf("DevPod copy timed out")
			}
			if out.Truncated || len(out.Stdout) > api.MaxDevPodExecOutputBytes {
				return fmt.Errorf("DevPod copy exceeds the transfer limit; use Artifact / S3 for larger files")
			}
			if out.ExitCode != 0 {
				return fmt.Errorf("DevPod copy failed (exit %d): %s", out.ExitCode, strings.TrimSpace(out.Stderr))
			}
			data, err := readDevPodCopy(out.Stdout, base)
			if err != nil {
				return err
			}
			dst := args[1]
			if info, err := os.Lstat(dst); err == nil && info.IsDir() {
				if !filepath.IsLocal(base) || filepath.Base(base) != base {
					return fmt.Errorf("remote filename is invalid on the local filesystem")
				}
				// Preserve how the filesystem resolves symlinks followed by "..".
				if !os.IsPathSeparator(dst[len(dst)-1]) {
					dst += string(os.PathSeparator)
				}
				dst += base
			}
			if force {
				return replaceDevPodCopy(dst, data)
			}
			f, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
			if err != nil {
				return err
			}
			_, err = f.Write(data)
			closeErr := f.Close()
			if err == nil {
				err = closeErr
			}
			if err != nil {
				_ = os.Remove(dst)
			}
			return err
		},
	}
	cmd.Flags().BoolVarP(&force, "force", "f", false, "Overwrite an existing local regular file")
	return cmd
}

func replaceDevPodCopy(dst string, data []byte) error {
	dir, _ := filepath.Split(dst)
	if dir == "" {
		dir = "."
	}
	tmp, err := os.CreateTemp(dir, ".heph-cp-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(data)
	if err := errors.Join(err, tmp.Close()); err != nil {
		return err
	}
	info, err := os.Lstat(dst)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	if err == nil && !info.Mode().IsRegular() {
		return fmt.Errorf("local destination %q must be a regular file", dst)
	}
	return os.Rename(tmp.Name(), dst)
}

func readDevPodCopy(encoded, name string) ([]byte, error) {
	archive, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return nil, fmt.Errorf("decode DevPod archive: %w", err)
	}
	reader := tar.NewReader(bytes.NewReader(archive))
	header, err := reader.Next()
	if err != nil {
		return nil, fmt.Errorf("read DevPod archive: %w", err)
	}
	if header.Name != name || header.Typeflag != tar.TypeReg {
		return nil, fmt.Errorf("DevPod archive must contain the requested regular file")
	}
	if header.Size > devPodCopyMaxBytes {
		return nil, fmt.Errorf("DevPod file exceeds 128 KiB; use Artifact / S3 for larger files")
	}
	data, err := io.ReadAll(reader)
	if err != nil {
		return nil, fmt.Errorf("read DevPod file: %w", err)
	}
	if _, err := reader.Next(); err != io.EOF {
		return nil, fmt.Errorf("invalid DevPod archive trailer")
	}
	return data, nil
}
