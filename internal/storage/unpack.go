package storage

import (
	"archive/tar"
	"archive/zip"
	"bufio"
	"compress/flate"
	"compress/gzip"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"io/fs"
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
// URL, into target. Entries are written to a work directory beside target and
// renamed into place once the whole archive was extracted, so a rejected or
// partial archive never publishes target. The mount holding target must
// include its parent directory and provide advisory directory locks. Only one
// attempt per version runs at a time.
func Unpack(ctx context.Context, source, target string) error {
	return unpack(ctx, source, target, UnpackLimits{MaxArchiveBytes, MaxUnpackedBytes, MaxUnpackedEntries})
}

func unpack(ctx context.Context, source, target string, limits UnpackLimits) error {
	target = filepath.Clean(target)
	parent := filepath.Dir(target)
	if err := os.MkdirAll(parent, 0755); err != nil {
		return err
	}
	work := workDir(target)
	unlock, err := lockWork(work)
	if err != nil {
		if errors.Is(err, errLockHeld) {
			return errors.New("another unpack of this version is in progress")
		}
		return fmt.Errorf("archive import needs an advisory directory lock on %s: %w", work, err)
	}
	// Released last: the lock outlives the work directory and everything in it.
	defer unlock()
	// Removed while the lock is still held; it stays when it still keeps a previous destination.
	defer os.Remove(work)
	defer os.RemoveAll(filepath.Join(work, "data"))
	defer os.Remove(filepath.Join(work, "archive"))
	if err := resetWork(work, target); err != nil {
		return err
	}
	if err := vacant(target); err != nil {
		return err
	}
	archive, err := openArchive(ctx, source, work, limits.ArchiveBytes)
	if err != nil {
		return err
	}
	defer archive.Close()
	staging := filepath.Join(work, "data")
	if err := os.Mkdir(staging, 0700); err != nil {
		return err
	}
	if err := extract(ctx, archive, staging, limits); err != nil {
		return err
	}
	if err := os.Chmod(staging, 0755); err != nil {
		return err
	}
	return publish(staging, target, filepath.Join(work, "previous"))
}

// vacant accepts a destination that is absent or an empty directory.
func vacant(target string) error {
	info, err := os.Lstat(target)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("destination %q is not a directory", target)
	}
	entries, err := os.ReadDir(target)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if len(entries) > 0 {
		return fmt.Errorf("%s already contains files", target)
	}
	return nil
}

// publish puts the finished tree at target. rename replaces an absent or an
// empty destination in one step, and a destination with files stays as it is.
// Where the volume does not replace a directory, the empty destination moves to
// previous, outside the scratch of this attempt, and returns when the tree
// does not arrive.
func publish(staging, target, previous string) error {
	renameErr := os.Rename(staging, target)
	if renameErr == nil {
		return nil
	}
	if err := vacant(target); err != nil {
		return err
	}
	if _, err := os.Lstat(target); err != nil {
		// Nothing is in the way, so the move itself failed.
		return renameErr
	}
	// The empty destination is still in its place: the volume left it there.
	if err := swap(staging, target, previous); err != nil {
		return err
	}
	// The tree is published; a previous destination left behind is settled by the next attempt.
	_ = os.Remove(previous)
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
			err = tree.directory(header.Name, header.Size)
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
		if info.IsDir() {
			err = errors.Join(zipDirectory(archive, entry), tree.directory(entry.Name, 0))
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

// zipDirectory checks a directory entry itself. Open returns EOF for a
// directory without reading the entry, so it proves nothing about the stored
// bytes or the checksum. Writers store a directory as a zero-byte entry with
// the checksum of no data, holding either nothing or an empty Deflate stream,
// and a data descriptor repeats that checksum.
func zipDirectory(archive io.ReaderAt, entry *zip.File) error {
	if entry.UncompressedSize64 != 0 {
		return fmt.Errorf("directory entry %q carries data", entry.Name)
	}
	if entry.CRC32 != 0 {
		return fmt.Errorf("directory entry %q declares a checksum of data", entry.Name)
	}
	offset, err := entry.DataOffset()
	if err != nil {
		return err
	}
	size := int64(entry.CompressedSize64)
	stored := &oneByteReader{r: io.NewSectionReader(archive, offset, size)}
	switch {
	case size == 0:
		if entry.Method != zip.Store {
			return zip.ErrFormat
		}
	case entry.Method == zip.Store:
		return fmt.Errorf("directory entry %q carries data", entry.Name)
	case entry.Method != zip.Deflate:
		return zip.ErrAlgorithm
	default:
		reader := flate.NewReader(stored)
		var payload [1]byte
		inflated, err := io.ReadFull(reader, payload[:])
		reader.Close()
		if inflated != 0 || stored.n != size {
			return fmt.Errorf("directory entry %q carries data", entry.Name)
		}
		if err != io.EOF {
			return err
		}
	}
	if entry.Flags&0x8 == 0 {
		return nil
	}
	// A data descriptor follows the stored bytes: an optional signature, then the checksum.
	var descriptor [8]byte
	if _, err := archive.ReadAt(descriptor[:], offset+size); err != nil {
		return err
	}
	checksum := binary.LittleEndian.Uint32(descriptor[4:8])
	if binary.LittleEndian.Uint32(descriptor[0:4]) != 0x08074b50 {
		checksum = binary.LittleEndian.Uint32(descriptor[0:4])
	}
	if checksum != entry.CRC32 {
		return fmt.Errorf("directory entry %q has a data descriptor with another checksum", entry.Name)
	}
	return nil
}

// oneByteReader hands out one byte per Read and counts them, which places the
// end of a Deflate stream exactly.
type oneByteReader struct {
	r io.Reader
	n int64
}

func (o *oneByteReader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	n, err := o.r.Read(p[:1])
	o.n += int64(n)
	return n, err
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

func (t *unpackTree) directory(name string, size int64) error {
	relative, err := archivePath(name, true)
	if err != nil {
		return err
	}
	if size != 0 {
		return fmt.Errorf("directory entry %q carries data", name)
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
