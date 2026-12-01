package workspacesync

import (
	"archive/tar"
	"fmt"
	"io"
	"path"
	"strings"
)

const (
	MaxArchiveBytes = 64 << 20
	MaxFileBytes    = 32 << 20
	MaxFiles        = 4096
	TypeDelete      = 'X'
)

func validName(name string) bool {
	if name == "" || len(name) > 4096 || strings.ContainsAny(name, "\\\x00") {
		return false
	}
	for _, part := range strings.Split(name, "/") {
		if part == "" || part == "." || part == ".." || strings.EqualFold(part, ".git") {
			return false
		}
	}
	return true
}

func Destination(dest string) (string, error) {
	if dest == "" || dest == "/workspace" {
		return "/workspace", nil
	}
	if suffix, ok := strings.CutPrefix(dest, "/workspace/"); ok && validName(suffix) {
		return dest, nil
	}
	return "", fmt.Errorf("destination must be /workspace or a normalized subdirectory")
}

// CopyArchive validates the complete tar stream and strips metadata that is
// unnecessary for transferring ordinary workspace files.
func CopyArchive(dst io.Writer, src io.Reader) (int, error) {
	bounded := &io.LimitedReader{R: src, N: MaxArchiveBytes + 1}
	reader := tar.NewReader(bounded)
	writer := tar.NewWriter(dst)
	files := make(map[string]bool)
	for {
		header, err := reader.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return 0, fmt.Errorf("invalid tar archive: %w", err)
		}
		name := header.Name
		deletion := header.Typeflag == TypeDelete && header.Size == 0
		if !validName(name) || (!deletion && header.Typeflag != tar.TypeReg) || header.Size < 0 || header.Size > MaxFileBytes {
			return 0, fmt.Errorf("invalid workspace tar entry %q", name)
		}
		if len(files) >= MaxFiles || files[name] {
			return 0, fmt.Errorf("workspace archive contains duplicate or too many files")
		}
		files[name] = true
		if deletion {
			name = "delete/" + name
		} else {
			name = "upload/" + name
		}
		if err := writer.WriteHeader(&tar.Header{Name: name, Mode: 0644 | header.Mode&0111, Size: header.Size}); err != nil {
			return 0, err
		}
		if _, err := io.Copy(writer, reader); err != nil {
			return 0, err
		}
	}
	// Archive EOF may precede HTTP EOF when clients pad tar blocks.
	var padding [4096]byte
	for {
		n, err := bounded.Read(padding[:])
		for _, b := range padding[:n] {
			if b != 0 {
				return 0, fmt.Errorf("unexpected data after the workspace tar archive")
			}
		}
		if err != nil {
			if err != io.EOF {
				return 0, err
			}
			break
		}
	}
	if bounded.N <= 0 {
		return 0, fmt.Errorf("workspace archive exceeds %d bytes", MaxArchiveBytes)
	}
	for name := range files {
		for parent := path.Dir(name); parent != "."; parent = path.Dir(parent) {
			if files[parent] {
				return 0, fmt.Errorf("workspace archive contains file and directory at %q", parent)
			}
		}
	}
	return len(files), writer.Close()
}
