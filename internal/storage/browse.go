package storage

import (
	"bytes"
	"encoding/json"
	"io"
	"io/fs"
	"os"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	"golang.org/x/sys/unix"
)

const browseScanLimit = 2000
const browsePageSize = 50
const browsePreviewLimit = 32 << 10
const BrowseOutputLimit = 256 << 10

func ValidateBrowse(p string, preview bool, offset int) error {
	if len(p) > 1024 || strings.ContainsAny(p, "\\\x00") || p == "." || (p != "" && !fs.ValidPath(p)) ||
		offset < 0 || offset > browseScanLimit || (preview && (p == "" || offset != 0)) {
		return api.Error{Code: "INVALID_ARGUMENT", Message: "invalid browse path or offset"}
	}
	return nil
}

func Browse(mount, base, p string, preview bool, offset int) (api.BrowseResult, error) {
	out := api.BrowseResult{Entries: []api.BrowseEntry{}}
	if err := ValidateBrowse(p, preview, offset); err != nil {
		return out, err
	}
	root, err := os.Open(mount)
	if err != nil {
		return out, err
	}
	defer root.Close()
	scope, err := openBrowsePath(root, base, unix.O_DIRECTORY)
	if err != nil {
		return out, api.Error{Code: "NOT_FOUND", Message: "output directory is unavailable"}
	}
	defer scope.Close()
	if p == "" {
		p = "."
	}
	f, err := openBrowsePath(scope, p, 0)
	if err != nil {
		return out, api.Error{Code: "NOT_FOUND", Message: "requested path is unavailable"}
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return out, err
	}
	if preview {
		if !info.Mode().IsRegular() {
			return out, api.Error{Code: "INVALID_ARGUMENT", Message: "preview requires a regular file"}
		}
		if info.Size() > browsePreviewLimit {
			return out, api.Error{Code: "INVALID_ARGUMENT", Message: "file exceeds the 32 KiB preview limit"}
		}
		data, err := io.ReadAll(io.LimitReader(f, browsePreviewLimit+1))
		if err != nil {
			return out, err
		}
		if len(data) > browsePreviewLimit || !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
			return out, api.Error{Code: "INVALID_ARGUMENT", Message: "preview requires UTF-8 text up to 32 KiB"}
		}
		out.Text = string(data)
		return out, nil
	}
	if !info.IsDir() {
		return out, api.Error{Code: "INVALID_ARGUMENT", Message: "listing requires a directory"}
	}
	names, err := f.Readdirnames(browseScanLimit + 1)
	if err != nil && err != io.EOF {
		return out, err
	}
	if len(names) > browseScanLimit {
		return out, api.Error{Code: "INVALID_ARGUMENT", Message: "directory exceeds the 2000-entry scan limit"}
	}
	slices.Sort(names)
	for i := offset; i < len(names); i++ {
		name := names[i]
		var entry unix.Stat_t
		if ValidateBrowse(name, false, 0) != nil || unix.Fstatat(int(f.Fd()), name, &entry, unix.AT_SYMLINK_NOFOLLOW) != nil {
			continue
		}
		kind := entry.Mode & unix.S_IFMT
		if kind != unix.S_IFDIR && kind != unix.S_IFREG {
			continue
		}
		if len(out.Entries) == browsePageSize {
			out.Next = i
			break
		}
		out.Entries = append(out.Entries, api.BrowseEntry{Name: name, Directory: kind == unix.S_IFDIR, Size: entry.Size})
	}
	return out, nil
}

func openBrowsePath(root *os.File, p string, flags int) (*os.File, error) {
	if !fs.ValidPath(p) {
		return nil, fs.ErrInvalid
	}
	parts := strings.Split(p, "/")
	current := root
	for i, part := range parts {
		mode := flags
		if i < len(parts)-1 {
			mode = unix.O_DIRECTORY
		}
		fd, err := unix.Openat(int(current.Fd()), part, mode|unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
		if current != root {
			current.Close()
		}
		if err != nil {
			return nil, err
		}
		current = os.NewFile(uintptr(fd), part)
	}
	return current, nil
}

// DumpHeader is the one JSON line a dump stream starts with: either the file's size or the
// refusal that answers the request.
type DumpHeader struct {
	Size  int64      `json:"size"`
	Error *api.Error `json:"error,omitempty"`
}

// DumpStream is a dump stream whose header is consumed: Body reads the file bytes that follow
// the header line, and Size is the length the header declared.
type DumpStream struct {
	Size int64
	Body io.Reader
}

// Dump streams one regular file of a browse mount to w: the same open rules as Browse, a
// one-line JSON header naming the size, then the bytes. A refusal returns the browse api.Error
// before anything is written; a failure after the header leaves a stream the declared size
// marks as truncated.
func Dump(mount, base, p string, w io.Writer) (int64, error) {
	if p == "" || ValidateBrowse(p, false, 0) != nil {
		return 0, api.Error{Code: "INVALID_ARGUMENT", Message: "invalid download path"}
	}
	root, err := os.Open(mount)
	if err != nil {
		return 0, err
	}
	defer root.Close()
	scope, err := openBrowsePath(root, base, unix.O_DIRECTORY)
	if err != nil {
		return 0, api.Error{Code: "NOT_FOUND", Message: "output directory is unavailable"}
	}
	defer scope.Close()
	f, err := openBrowsePath(scope, p, 0)
	if err != nil {
		return 0, api.Error{Code: "NOT_FOUND", Message: "requested path is unavailable"}
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return 0, err
	}
	if !info.Mode().IsRegular() {
		return 0, api.Error{Code: "INVALID_ARGUMENT", Message: "download requires a regular file"}
	}
	if err := json.NewEncoder(w).Encode(DumpHeader{Size: info.Size()}); err != nil {
		return 0, err
	}
	if _, err := io.CopyN(w, f, info.Size()); err != nil {
		return 0, err
	}
	return info.Size(), nil
}
