package storage

import (
	"archive/tar"
	"archive/zip"
	"bufio"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

// Limits on one uploaded archive: the stored object, the bytes it extracts to
// and the files and directories it may create.
const (
	MaxArchiveBytes   = 20 << 30
	MaxUnpackedBytes  = 20 << 30
	MaxArchiveEntries = 100_000
)

type UnpackLimits struct {
	ArchiveBytes, UnpackedBytes int64
	Entries                     int
}

// Unpack extracts the tar.gz or zip archive at source, a local file or an HTTP
// URL, into target. Entries are written to a scratch directory beside target
// and moved into place with one rename, so a rejected or partial archive never
// publishes target. The mount holding target must include its parent directory.
func Unpack(ctx context.Context, source, target string) error {
	return unpack(ctx, source, target, UnpackLimits{MaxArchiveBytes, MaxUnpackedBytes, MaxArchiveEntries})
}

func unpack(ctx context.Context, source, target string, limits UnpackLimits) error {
	target = filepath.Clean(target)
	parent := filepath.Dir(target)
	if err := os.MkdirAll(parent, 0755); err != nil {
		return err
	}
	// A killed helper cannot remove its own scratch directory.
	stale, _ := filepath.Glob(filepath.Join(parent, scratchPrefix(target)+"*"))
	for _, dir := range stale {
		if err := os.RemoveAll(dir); err != nil {
			return err
		}
	}
	switch entries, err := os.ReadDir(target); {
	case err == nil && len(entries) > 0:
		return fmt.Errorf("%s already contains files", target)
	case err != nil && !errors.Is(err, os.ErrNotExist):
		return err
	}
	scratch, err := os.MkdirTemp(parent, scratchPrefix(target))
	if err != nil {
		return err
	}
	defer os.RemoveAll(scratch)
	archive, err := openArchive(ctx, source, scratch, limits.ArchiveBytes)
	if err != nil {
		return err
	}
	defer archive.Close()
	staging := filepath.Join(scratch, "data")
	if err := os.Mkdir(staging, 0700); err != nil {
		return err
	}
	if err := extract(ctx, archive, staging, limits); err != nil {
		return err
	}
	if err := os.Chmod(staging, 0755); err != nil {
		return err
	}
	// An empty target, left by an earlier import or binding, gives way to the rename.
	if err := os.Remove(target); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return os.Rename(staging, target)
}

func scratchPrefix(target string) string {
	return ".unpack-" + filepath.Base(target) + "-"
}

// openArchive returns the archive as a file, downloading it into dir when
// source is a URL. Messages omit the URL, which carries its own signature.
func openArchive(ctx context.Context, source, dir string, max int64) (*os.File, error) {
	tooLarge := fmt.Errorf("archive is larger than %d bytes", max)
	if !strings.HasPrefix(source, "http://") && !strings.HasPrefix(source, "https://") {
		file, err := os.Open(source)
		if err != nil {
			return nil, err
		}
		info, err := file.Stat()
		if err != nil || !info.Mode().IsRegular() {
			file.Close()
			return nil, errors.Join(err, errors.New("archive must be a regular file"))
		}
		if info.Size() > max {
			file.Close()
			return nil, tooLarge
		}
		return file, nil
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, source, nil)
	if err != nil {
		return nil, errors.New("invalid archive URL")
	}
	response, err := DirectHTTP.Do(request)
	if err != nil {
		// Drop the *url.Error wrapper, which prints the signed URL.
		if cause := errors.Unwrap(err); cause != nil {
			err = cause
		}
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("archive S3 response: %s", response.Status)
	}
	if response.ContentLength > max {
		return nil, tooLarge
	}
	file, err := os.OpenFile(filepath.Join(dir, "archive"), os.O_RDWR|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return nil, err
	}
	n, err := io.Copy(file, io.LimitReader(response.Body, max+1))
	if err == nil && n > max {
		err = tooLarge
	}
	if err == nil {
		_, err = file.Seek(0, io.SeekStart)
	}
	if err != nil {
		file.Close()
		return nil, err
	}
	return file, nil
}

func extract(ctx context.Context, archive *os.File, staging string, limits UnpackLimits) error {
	root, err := os.OpenRoot(staging)
	if err != nil {
		return err
	}
	defer root.Close()
	tree := &unpackTree{ctx: ctx, root: root, limits: limits}
	buffered := bufio.NewReader(archive)
	head, _ := buffered.Peek(2)
	switch {
	case len(head) == 2 && head[0] == 0x1f && head[1] == 0x8b:
		return extractTar(tree, buffered)
	case string(head) == "PK":
		info, err := archive.Stat()
		if err != nil {
			return err
		}
		return extractZip(tree, archive, info.Size())
	default:
		return errors.New("archive must be tar.gz or zip")
	}
}

func extractTar(tree *unpackTree, source io.Reader) error {
	compressed, err := gzip.NewReader(source)
	if err != nil {
		return err
	}
	archive := tar.NewReader(compressed)
	for {
		header, err := archive.Next()
		if err == io.EOF {
			// The tar end marker precedes the gzip trailer, whose checksum is
			// the only integrity check of a tar.gz archive.
			_, err = io.Copy(io.Discard, compressed)
			return err
		}
		if err != nil {
			return err
		}
		if err = tree.next(); err != nil {
			return err
		}
		switch header.Typeflag {
		case tar.TypeDir:
			err = tree.directory(header.Name)
		case tar.TypeReg, tar.TypeRegA:
			err = tree.file(header.Name, header.Size, archive)
		default:
			err = fmt.Errorf("archive entry %q is not a regular file or directory", header.Name)
		}
		if err != nil {
			return err
		}
	}
}

func extractZip(tree *unpackTree, archive *os.File, size int64) error {
	reader, err := zip.NewReader(archive, size)
	if err != nil {
		return err
	}
	for _, entry := range reader.File {
		if err := tree.next(); err != nil {
			return err
		}
		info := entry.FileInfo()
		if info.IsDir() {
			err = tree.directory(entry.Name)
		} else if !info.Mode().IsRegular() {
			err = fmt.Errorf("archive entry %q is not a regular file or directory", entry.Name)
		} else {
			var body io.ReadCloser
			if body, err = entry.Open(); err == nil {
				err = errors.Join(tree.file(entry.Name, int64(entry.UncompressedSize64), body), body.Close())
			}
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// unpackTree writes below a staging root and admits a bounded number of entries.
type unpackTree struct {
	ctx     context.Context
	root    *os.Root
	limits  UnpackLimits
	entries int
	written int64
}

// next admits one more archive entry, directory or file.
func (t *unpackTree) next() error {
	t.entries++
	if t.entries > t.limits.Entries {
		return fmt.Errorf("archive has more than %d entries", t.limits.Entries)
	}
	return t.ctx.Err()
}

func (t *unpackTree) directory(name string) error {
	relative, err := entryPath(name, true)
	if err != nil || relative == "" {
		return err
	}
	return mkdirParents(t.root, relative+"/", func(dir string) error { return t.next() })
}

func (t *unpackTree) file(name string, size int64, body io.Reader) error {
	relative, err := entryPath(name, false)
	if err != nil {
		return err
	}
	if size < 0 || size > t.limits.UnpackedBytes-t.written {
		return fmt.Errorf("archive extracts to more than %d bytes", t.limits.UnpackedBytes)
	}
	if err := mkdirParents(t.root, relative, func(dir string) error { return t.next() }); err != nil {
		return err
	}
	out, err := t.root.OpenFile(relative, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0644)
	if err != nil {
		return err
	}
	n, err := io.CopyN(out, contextReader{t.ctx, body}, size)
	t.written += n
	if errors.Is(err, io.EOF) {
		err = io.ErrUnexpectedEOF
	}
	if err == nil {
		// Reading past the declared size verifies zip checksums and rejects
		// entries that turn out larger than declared.
		var extra [1]byte
		switch _, probe := io.ReadFull(contextReader{t.ctx, body}, extra[:]); {
		case probe == io.EOF:
		case probe == nil:
			err = fmt.Errorf("archive entry %q is larger than declared", name)
		default:
			err = probe
		}
	}
	return errors.Join(err, out.Close())
}

// entryPath maps a member name to its path below the staging root. It accepts
// canonical relative names, with the leading "./" that `tar -C dir -c .` writes.
func entryPath(name string, directory bool) (string, error) {
	if directory && (name == "." || name == "./") {
		return "", nil
	}
	relative, err := Relative(strings.TrimPrefix(name, "./"))
	if err != nil || relative == "" {
		return "", fmt.Errorf("unsafe archive entry path %q", name)
	}
	return relative, nil
}

// contextReader stops a long copy when the helper is asked to terminate.
type contextReader struct {
	ctx context.Context
	r   io.Reader
}

func (c contextReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}
