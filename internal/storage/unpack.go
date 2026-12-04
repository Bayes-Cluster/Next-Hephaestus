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
	"path"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Limits on one uploaded archive: the stored object, the bytes it extracts to
// and the files and directories it may create.
const (
	MaxArchiveBytes    = 20 << 30
	MaxUnpackedBytes   = 20 << 30
	MaxUnpackedEntries = 100_000
)

type UnpackLimits struct {
	ArchiveBytes, UnpackedBytes int64
	Entries                     int
}

// Unpack extracts the tar.gz or zip archive at source, a local file or an HTTP
// URL, into target. Entries are written to a scratch directory beside target
// and renamed into place once the whole archive was extracted, so a rejected
// or partial archive never publishes target. The mount holding target must
// include its parent directory. A second attempt for the same version fails
// while the first still runs.
func Unpack(ctx context.Context, source, target string) error {
	return unpack(ctx, source, target, UnpackLimits{MaxArchiveBytes, MaxUnpackedBytes, MaxUnpackedEntries})
}

func unpack(ctx context.Context, source, target string, limits UnpackLimits) error {
	target = filepath.Clean(target)
	parent := filepath.Dir(target)
	if err := os.MkdirAll(parent, 0755); err != nil {
		return err
	}
	if err := sweepScratch(parent, scratchPrefix(target)); err != nil {
		return err
	}
	if err := vacant(target); err != nil {
		return err
	}
	scratch, unlock, err := newScratch(parent, scratchPrefix(target))
	if err != nil {
		return err
	}
	// The scratch is removed while this attempt still holds its lock.
	defer unlock()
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
	return publish(staging, target)
}

// vacant accepts a destination that is absent or an empty directory.
func vacant(target string) error {
	entries, err := os.ReadDir(target)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if len(entries) > 0 {
		return fmt.Errorf("%s already contains files", target)
	}
	return nil
}

// publish moves the finished tree into place. An existing destination is an
// empty directory: it moves aside and returns if the move fails, so a failed
// unpack never loses it.
func publish(staging, target string) error {
	previous := staging + ".previous"
	moved := false
	if _, err := os.Lstat(target); err == nil {
		if err := vacant(target); err != nil {
			return err
		}
		if err := os.Rename(target, previous); err != nil {
			return err
		}
		moved = true
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.Rename(staging, target); err != nil {
		if moved {
			err = errors.Join(err, os.Rename(previous, target))
		}
		return err
	}
	return nil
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
		if err = tree.ctx.Err(); err != nil {
			return err
		}
		switch {
		case header.Typeflag == tar.TypeDir:
			err = tree.directory(header.Name, header.Size, archive)
		case header.Typeflag != tar.TypeReg && header.Typeflag != tar.TypeRegA:
			err = fmt.Errorf("archive entry %q is not a regular file or directory", header.Name)
		case strings.HasSuffix(header.Name, "/"):
			// A name that ends in a slash denotes a directory.
			err = fmt.Errorf("directory entry %q carries data", header.Name)
		default:
			err = tree.file(header.Name, header.Size, archive)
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
		if err := tree.ctx.Err(); err != nil {
			return err
		}
		info := entry.FileInfo()
		if !info.IsDir() && !info.Mode().IsRegular() {
			return fmt.Errorf("archive entry %q is not a regular file or directory", entry.Name)
		}
		body, err := entry.Open()
		if err != nil {
			return err
		}
		if info.IsDir() {
			err = tree.directory(entry.Name, int64(entry.UncompressedSize64), body)
		} else {
			err = tree.file(entry.Name, int64(entry.UncompressedSize64), body)
		}
		if err = errors.Join(err, body.Close()); err != nil {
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

// created admits one more file or directory in the extracted tree. mkdirParents
// names the directory it created; a file passes an empty name.
func (t *unpackTree) created(string) error {
	t.entries++
	if t.entries > t.limits.Entries {
		return fmt.Errorf("archive extracts to more than %d files and directories", t.limits.Entries)
	}
	return t.ctx.Err()
}

func (t *unpackTree) directory(name string, size int64, body io.Reader) error {
	relative, err := archivePath(name, true)
	if err != nil {
		return err
	}
	if size != 0 {
		return fmt.Errorf("directory entry %q carries data", name)
	}
	// Reading to the end verifies the entry holds no data after all.
	if err := copyPayload(t.ctx, io.Discard, size, body); err != nil {
		return err
	}
	if relative == "" {
		return nil
	}
	return mkdirParents(t.root, relative+"/", t.created)
}

func (t *unpackTree) file(name string, size int64, body io.Reader) error {
	relative, err := archivePath(name, false)
	if err != nil {
		return err
	}
	if size < 0 || size > t.limits.UnpackedBytes-t.written {
		return fmt.Errorf("archive extracts to more than %d bytes", t.limits.UnpackedBytes)
	}
	if err := mkdirParents(t.root, relative, t.created); err != nil {
		return err
	}
	out, err := t.root.OpenFile(relative, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0644)
	if err != nil {
		return err
	}
	err = t.created("")
	if err == nil {
		t.written += size
		err = copyPayload(t.ctx, out, size, body)
	}
	return errors.Join(err, out.Close())
}

// copyPayload writes exactly size bytes of body to out. Reading past the
// declared size verifies zip checksums and rejects an entry that turns out
// larger than declared; a shorter one is a truncated archive.
func copyPayload(ctx context.Context, out io.Writer, size int64, body io.Reader) error {
	n, err := io.CopyN(out, contextReader{ctx, body}, size)
	if errors.Is(err, io.EOF) {
		return fmt.Errorf("archive entry is %d bytes shorter than declared", size-n)
	}
	if err != nil {
		return err
	}
	var extra [1]byte
	switch _, probe := io.ReadFull(contextReader{ctx, body}, extra[:]); {
	case probe == io.EOF:
		return nil
	case probe == nil:
		return errors.New("archive entry is larger than declared")
	default:
		return probe
	}
}

// maxPathBytes is the longest relative path a Linux process can pass to open.
const maxPathBytes = 4096

// archivePath maps a member name to its path below the staging root. It
// accepts relative Unix paths of valid UTF-8, with the leading "./" that
// `tar -C dir -c .` writes, and refuses every name that could leave the root
// or cannot be named portably.
func archivePath(name string, directory bool) (string, error) {
	if directory && (name == "." || name == "./") {
		return "", nil
	}
	p := strings.TrimSuffix(strings.TrimPrefix(name, "./"), "/")
	if p == "" || len(p) > maxPathBytes || strings.HasPrefix(p, "/") || p == "." || p == ".." || strings.HasPrefix(p, "../") ||
		path.Clean(p) != p || !utf8.ValidString(p) || strings.ContainsAny(p, "\\\x00") || strings.ContainsFunc(p, unicode.IsControl) {
		return "", fmt.Errorf("unsafe archive entry path %q", name)
	}
	return p, nil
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
