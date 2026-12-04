package storage

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/flate"
	"compress/gzip"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// member is one archive entry: a regular file with body unless kind is set.
type member struct {
	name, body, link string
	kind             byte // tar typeflag; symlinks are stored with Unix mode bits in zips
	mode             int64
	store            bool
}

func build(t *testing.T, format string, members []member) []byte {
	t.Helper()
	var buf bytes.Buffer
	if format == "tar.gz" {
		compressed := gzip.NewWriter(&buf)
		if _, err := compressed.Write(tarBytes(t, members)); err != nil {
			t.Fatal(err)
		}
		if err := compressed.Close(); err != nil {
			t.Fatal(err)
		}
		return buf.Bytes()
	}
	archive := zip.NewWriter(&buf)
	for _, m := range members {
		header := &zip.FileHeader{Name: m.name, Method: zip.Deflate}
		switch {
		case m.kind == tar.TypeSymlink:
			header.CreatorVersion, header.ExternalAttrs = 3<<8, uint32(unix.S_IFLNK|0777)<<16
		case m.store || strings.HasSuffix(m.name, "/"):
			header.Method = zip.Store
		}
		out, err := archive.CreateHeader(header)
		if err != nil {
			t.Fatal(err)
		}
		body := m.body
		if m.kind == tar.TypeSymlink {
			body = m.link
		}
		if _, err := out.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func tarBytes(t *testing.T, members []member) []byte {
	t.Helper()
	var raw bytes.Buffer
	archive := tar.NewWriter(&raw)
	for _, m := range members {
		kind := m.kind
		if kind == 0 {
			kind = tar.TypeReg
			if strings.HasSuffix(m.name, "/") {
				kind = tar.TypeDir
			}
		}
		header := &tar.Header{Name: m.name, Typeflag: kind, Linkname: m.link, Mode: 0644, Devmajor: 1, Devminor: 3}
		if kind == tar.TypeReg {
			header.Size, header.Mode = int64(len(m.body)), m.mode
		}
		if err := archive.WriteHeader(header); err != nil {
			t.Fatal(err)
		}
		if _, err := archive.Write([]byte(m.body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	return raw.Bytes()
}

// patchTar edits the header block of one regular member and repairs its checksum.
func patchTar(t *testing.T, m member, edit func([]byte)) []byte {
	t.Helper()
	raw := tarBytes(t, []member{m})
	block := raw[:512]
	edit(block)
	copy(block[148:156], []byte("        "))
	sum := 0
	for _, b := range block {
		sum += int(b)
	}
	copy(block[148:156], []byte(fmt.Sprintf("%06o\x00 ", sum)))
	return raw
}

// unpackBytes unpacks archive into a fresh directory and returns the target.
func unpackBytes(t *testing.T, archive []byte, limits UnpackLimits) (string, error) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "upload"), archive, 0600); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(dir, "m", "v1")
	return target, unpack(t.Context(), filepath.Join(dir, "upload"), target, limits)
}

var testLimits = UnpackLimits{ArchiveBytes: 1 << 20, UnpackedBytes: 1 << 20, Entries: 1000}

// listing returns every path below root with its permission bits and content.
func listing(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(root, func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, name)
		if entry.IsDir() {
			out[rel+"/"] = fmt.Sprintf("%04o", info.Mode().Perm())
			return nil
		}
		data, err := os.ReadFile(name)
		if err != nil {
			return err
		}
		out[rel] = fmt.Sprintf("%04o %s", info.Mode().Perm(), data)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func names(dir string) []string {
	entries, _ := os.ReadDir(dir)
	out := []string{}
	for _, entry := range entries {
		out = append(out, entry.Name())
	}
	return out
}

func TestUnpackExtractsArchives(t *testing.T) {
	members := []member{
		{name: "./"},
		{name: "model/", mode: 0700},
		{name: "model/weights.bin", body: "weights", mode: 0777},
		{name: "model/docs/readme.md", body: "# model"},
		{name: "empty.txt"},
		{name: "./top.txt", body: "top"},
	}
	want := map[string]string{
		"./": "0755", "model/": "0755", "model/weights.bin": "0644 weights",
		"model/docs/": "0755", "model/docs/readme.md": "0644 # model",
		"empty.txt": "0644 ", "top.txt": "0644 top",
	}
	archives := map[string][]byte{}
	for _, format := range []string{"tar.gz", "zip"} {
		archives[format] = build(t, format, members)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("download method %s", r.Method)
		}
		_, _ = w.Write(archives[r.URL.Path[1:]])
	}))
	defer server.Close()
	for _, format := range []string{"tar.gz", "zip"} {
		for _, source := range []string{"file", "url"} {
			t.Run(format+"/"+source, func(t *testing.T) {
				dir := t.TempDir()
				parent, target := filepath.Join(dir, "datasets", "model"), filepath.Join(dir, "datasets", "model", "v1")
				from := server.URL + "/" + format
				if source == "file" {
					from = filepath.Join(dir, "upload."+format)
					if err := os.WriteFile(from, archives[format], 0600); err != nil {
						t.Fatal(err)
					}
					// An empty version directory, as created by a binding, is replaced.
					if err := os.MkdirAll(target, 0700); err != nil {
						t.Fatal(err)
					}
				}
				if err := unpack(t.Context(), from, target, testLimits); err != nil {
					t.Fatalf("unpack: %v", err)
				}
				if got := listing(t, target); !maps.Equal(got, want) {
					t.Fatalf("tree = %v, want %v", got, want)
				}
				if !slices.Equal(names(parent), []string{"v1"}) {
					t.Fatalf("scratch left behind: %v", names(parent))
				}
			})
		}
	}
}

func TestUnpackRejectsUnsafeEntries(t *testing.T) {
	both := []string{"tar.gz", "zip"}
	only := func(format string) []string { return []string{format} }
	random := make([]byte, 64<<10)
	rand.New(rand.NewSource(1)).Read(random)
	big := []member{{name: "big.bin", body: string(random)}, {name: "after.txt", body: "after"}}
	// zipSize rewrites the uncompressed size that the central directory declares for its first member.
	zipSize := func(archive []byte, size uint32) []byte {
		binary.LittleEndian.PutUint32(archive[bytes.Index(archive, []byte("PK\x01\x02"))+24:], size)
		return archive
	}
	cases := []struct {
		name, want string
		formats    []string
		members    []member
		edit       func([]byte) []byte
	}{
		{"parent traversal", "unsafe archive entry path", both, []member{{name: "../escape", body: "x"}}, nil},
		{"absolute path", "unsafe archive entry path", both, []member{{name: "/etc/passwd", body: "x"}}, nil},
		{"inner traversal", "unsafe archive entry path", both, []member{{name: "a/../../b"}}, nil},
		{"dot segment", "unsafe archive entry path", both, []member{{name: "a/./b"}}, nil},
		{"backslash", "unsafe archive entry path", both, []member{{name: `dir\file`}}, nil},
		{"control character", "unsafe archive entry path", both, []member{{name: "line\nbreak"}}, nil},
		{"component over the filesystem limit", "file name too long", both, []member{{name: strings.Repeat("a", 1100)}}, nil},
		{"root as file", "unsafe archive entry path", only("tar.gz"), []member{{name: ".", body: "x"}}, nil},
		{"symbolic link", "not a regular file or directory", both, []member{{name: "link", kind: tar.TypeSymlink, link: "../../etc"}}, nil},
		{"hard link", "not a regular file or directory", only("tar.gz"), []member{{name: "hard", kind: tar.TypeLink, link: "target"}}, nil},
		{"device and fifo", "not a regular file or directory", only("tar.gz"), []member{{name: "zero", kind: tar.TypeChar}, {name: "pipe", kind: tar.TypeFifo}}, nil},
		{"file used as directory", "", both, []member{{name: "file", body: "x"}, {name: "file/child"}}, nil},
		{"directory used as file", "", both, []member{{name: "dir/"}, {name: "dir", body: "x"}}, nil},
		{"duplicate file", "file exists", both, []member{{name: "same", body: "one"}, {name: "same", body: "two"}}, nil},
		{"cut inside entry", "", both, big, func(b []byte) []byte { return b[:len(b)/2] }},
		{"missing gzip trailer", "", only("tar.gz"), big, func(b []byte) []byte { return b[:len(b)-8] }},
		{"smaller than declared", "", only("zip"), []member{{name: "data", body: "hello", store: true}}, func(b []byte) []byte { return zipSize(b, 50) }},
		{"larger than declared", "", only("zip"), []member{{name: "data", body: "hello", store: true}}, func(b []byte) []byte { return zipSize(b, 1) }},
	}
	for _, tc := range cases {
		for _, format := range tc.formats {
			t.Run(format+"/"+tc.name, func(t *testing.T) {
				dir := t.TempDir()
				parent, target := filepath.Join(dir, "datasets", "model"), filepath.Join(dir, "datasets", "model", "v1")
				archive := build(t, format, tc.members)
				if tc.edit != nil {
					archive = tc.edit(archive)
				}
				if err := os.WriteFile(filepath.Join(dir, "upload"), archive, 0600); err != nil {
					t.Fatal(err)
				}
				err := unpack(t.Context(), filepath.Join(dir, "upload"), target, testLimits)
				if err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("unpack = %v, want an error containing %q", err, tc.want)
				}
				if _, err := os.Lstat(target); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("published target: %v", err)
				}
				if len(names(parent)) != 0 {
					t.Fatalf("scratch left behind: %v", names(parent))
				}
			})
		}
	}
}

func TestUnpackRejectsOtherFormats(t *testing.T) {
	var raw, compressed bytes.Buffer
	plain := tar.NewWriter(&raw)
	if err := plain.WriteHeader(&tar.Header{Name: "a", Size: 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := plain.Write([]byte("x")); err != nil {
		t.Fatal(err)
	}
	plain.Close()
	gz := gzip.NewWriter(&compressed)
	if _, err := gz.Write([]byte("not a tar archive")); err != nil {
		t.Fatal(err)
	}
	gz.Close()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "folder"), 0700); err != nil {
		t.Fatal(err)
	}
	for path, data := range map[string][]byte{
		"upload": []byte("PK\x03\x04 broken"), "text": []byte("hello"), "plain-tar": raw.Bytes(), "empty": nil, "gzip-only": compressed.Bytes(),
	} {
		if err := os.WriteFile(filepath.Join(dir, path), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, source := range []string{"upload", "text", "plain-tar", "empty", "gzip-only", "folder"} {
		target := filepath.Join(dir, "models", "m", source)
		if err := unpack(t.Context(), filepath.Join(dir, source), target, testLimits); err == nil {
			t.Fatalf("unpacked %s", source)
		} else if _, stat := os.Lstat(target); !errors.Is(stat, os.ErrNotExist) {
			t.Fatalf("published %s", source)
		}
	}
}

func TestUnpackLimits(t *testing.T) {
	pair := build(t, "tar.gz", []member{{name: "a", body: "123456"}, {name: "b", body: "1234"}})
	nested := build(t, "zip", []member{{name: "a/b/c/one", body: "x"}})
	for _, tc := range []struct {
		name    string
		archive []byte
		limits  UnpackLimits
		want    string
	}{
		{"exact bytes", pair, UnpackLimits{ArchiveBytes: 1 << 20, UnpackedBytes: 10, Entries: 10}, ""},
		{"one byte over", pair, UnpackLimits{ArchiveBytes: 1 << 20, UnpackedBytes: 9, Entries: 10}, "extracts to more than 9 bytes"},
		{"exact entries", pair, UnpackLimits{ArchiveBytes: 1 << 20, UnpackedBytes: 10, Entries: 2}, ""},
		{"one entry over", pair, UnpackLimits{ArchiveBytes: 1 << 20, UnpackedBytes: 10, Entries: 1}, "more than 1 files and directories"},
		{"implicit directories count", nested, UnpackLimits{ArchiveBytes: 1 << 20, UnpackedBytes: 10, Entries: 4}, ""},
		{"implicit directories over", nested, UnpackLimits{ArchiveBytes: 1 << 20, UnpackedBytes: 10, Entries: 3}, "more than 3 files and directories"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			target := filepath.Join(dir, "m", "v1")
			if err := os.WriteFile(filepath.Join(dir, "upload"), tc.archive, 0600); err != nil {
				t.Fatal(err)
			}
			err := unpack(t.Context(), filepath.Join(dir, "upload"), target, tc.limits)
			if tc.want == "" {
				if err != nil || len(listing(t, target)) == 0 {
					t.Fatalf("unpack = %v", err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.want) || len(names(filepath.Dir(target))) != 0 {
				t.Fatalf("unpack = %v, want %q and no scratch", err, tc.want)
			}
		})
	}
	dir := t.TempDir()
	target := filepath.Join(dir, "m", "v1")
	if err := os.WriteFile(filepath.Join(dir, "upload"), pair, 0600); err != nil {
		t.Fatal(err)
	}
	if err := unpack(t.Context(), filepath.Join(dir, "upload"), target, UnpackLimits{ArchiveBytes: int64(len(pair)), UnpackedBytes: 10, Entries: 10}); err != nil {
		t.Fatalf("archive at the size limit: %v", err)
	}
	if err := unpack(t.Context(), filepath.Join(dir, "upload"), filepath.Join(dir, "m", "v2"),
		UnpackLimits{ArchiveBytes: int64(len(pair)) - 1, UnpackedBytes: 10, Entries: 10}); err == nil || !strings.Contains(err.Error(), "larger than") {
		t.Fatalf("archive over the size limit = %v", err)
	}
	// A populated version is refused before anything is extracted or removed.
	os.WriteFile(filepath.Join(target, "a"), []byte("kept"), 0644)
	os.Remove(filepath.Join(target, "b"))
	if err := unpack(t.Context(), filepath.Join(dir, "upload"), target, testLimits); err == nil || !strings.Contains(err.Error(), "already contains files") {
		t.Fatalf("populated target = %v", err)
	}
	if got := listing(t, target); !maps.Equal(got, map[string]string{"./": "0755", "a": "0644 kept"}) {
		t.Fatalf("populated target changed: %v", got)
	}
}

func TestUnpackWorkDirectory(t *testing.T) {
	parent := filepath.Join(t.TempDir(), "models", "m")
	if err := os.MkdirAll(parent, 0700); err != nil {
		t.Fatal(err)
	}
	upload := filepath.Join(filepath.Dir(parent), "upload")
	if err := os.WriteFile(upload, build(t, "zip", []member{{name: "weights", body: "w"}}), 0600); err != nil {
		t.Fatal(err)
	}
	work, other := filepath.Join(parent, ".unpack-v1"), filepath.Join(parent, ".unpack-v1-debug")
	for _, dir := range []string{work, other} {
		if err := os.MkdirAll(filepath.Join(dir, "data"), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "data", "partial"), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	target := filepath.Join(parent, "v1")
	left := filepath.Join(work, "data", "partial")
	// The lock of a running attempt is taken before anything in its directory is inspected.
	unlock, err := lockDir(work)
	if err != nil {
		t.Fatal(err)
	}
	if err := unpack(t.Context(), upload, target, testLimits); err == nil || !strings.Contains(err.Error(), "in progress") {
		t.Fatalf("attempt beside a running helper = %v", err)
	}
	if _, err := os.Stat(left); err != nil {
		t.Fatalf("running helper's work changed: %v", err)
	}
	unlock()
	// A volume without advisory directory locks gets no unpack at all.
	supported := flock
	flock = func(int, int) error { return unix.ENOLCK }
	t.Cleanup(func() { flock = supported })
	if err := unpack(t.Context(), upload, target, testLimits); err == nil || !strings.Contains(err.Error(), "needs an advisory directory lock") {
		t.Fatalf("volume without directory locks = %v", err)
	}
	if _, err := os.Stat(left); err != nil {
		t.Fatalf("refused attempt touched the work directory: %v", err)
	}
	flock = supported
	// The next attempt clears the work of its own version and leaves a neighbouring version alone.
	if err := unpack(t.Context(), upload, target, testLimits); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(names(parent), []string{".unpack-v1-debug", "v1"}) || !slices.Equal(names(filepath.Join(other, "data")), []string{"partial"}) {
		t.Fatalf("work after retry = %v, %v", names(parent), names(other))
	}
}

func TestUnpackRejectsStaleLock(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "work")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	supported := flock
	t.Cleanup(func() { flock = supported })
	flock = func(fd, how int) error {
		if err := os.Rename(dir, dir+".old"); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
		return supported(fd, how)
	}
	if unlock, err := lockDir(dir); !errors.Is(err, os.ErrNotExist) {
		if unlock != nil {
			unlock()
		}
		t.Fatalf("lock on replaced directory = %v", err)
	}
}

func TestUnpackSimultaneousAttempts(t *testing.T) {
	dir := t.TempDir()
	members := []member{}
	for i := range 200 {
		members = append(members, member{name: fmt.Sprintf("model/shard-%03d", i), body: "weights"})
	}
	archive := build(t, "tar.gz", members)
	upload, target := filepath.Join(dir, "upload"), filepath.Join(dir, "models", "m", "v1")
	if err := os.WriteFile(upload, archive, 0600); err != nil {
		t.Fatal(err)
	}
	// Every attempt starts at the same moment, so several may have looked for the
	// work directory before any of them created it.
	const attempts = 8
	var ready sync.WaitGroup
	start := make(chan struct{})
	results := make(chan error, attempts)
	for range attempts {
		ready.Add(1)
		go func() {
			ready.Done()
			<-start
			results <- unpack(t.Context(), upload, target, testLimits)
		}()
	}
	ready.Wait()
	close(start)
	succeeded := 0
	for range attempts {
		err := <-results
		switch {
		case err == nil:
			succeeded++
		case strings.Contains(err.Error(), "in progress"), strings.Contains(err.Error(), "already contains files"):
		default:
			t.Fatalf("attempt = %v", err)
		}
	}
	want := map[string]string{"./": "0755", "model/": "0755"}
	for _, m := range members {
		want[m.name] = "0644 weights"
	}
	if succeeded != 1 || !maps.Equal(listing(t, target), want) || !slices.Equal(names(filepath.Dir(target)), []string{"v1"}) {
		t.Fatalf("succeeded = %d, scratch = %v", succeeded, names(filepath.Dir(target)))
	}
}

func TestUnpackKeepsRunningAttempt(t *testing.T) {
	archive := build(t, "tar.gz", []member{{name: "first", body: "one"}, {name: "second", body: "two"}})
	started := make(chan struct{})
	held, release := context.WithCancel(t.Context())
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(archive[:len(archive)/2])
		w.(http.Flusher).Flush()
		close(started)
		select {
		case <-held.Done():
			_, _ = w.Write(archive[len(archive)/2:])
		case <-r.Context().Done():
		}
	}))
	defer server.Close()
	// Runs first: a failed assertion must not leave the handler blocked for server.Close.
	defer release()
	rejected := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusForbidden) }))
	defer rejected.Close()
	target := filepath.Join(t.TempDir(), "models", "m", "v1")
	first := make(chan error, 1)
	go func() { first <- unpack(t.Context(), server.URL+"/upload.tar.gz", target, testLimits) }()
	<-started
	// Attempts for the same version that start while the first is still running fail
	// without touching its scratch directory.
	for range 3 {
		if err := unpack(t.Context(), rejected.URL+"/upload.tar.gz", target, testLimits); err == nil || !strings.Contains(err.Error(), "in progress") {
			t.Fatalf("concurrent attempt = %v", err)
		}
	}
	release()
	select {
	case err := <-first:
		if err != nil {
			t.Fatalf("first attempt = %v", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("first attempt did not finish")
	}
	want := map[string]string{"./": "0755", "first": "0644 one", "second": "0644 two"}
	if got := listing(t, target); !maps.Equal(got, want) || !slices.Equal(names(filepath.Dir(target)), []string{"v1"}) {
		t.Fatalf("tree = %v, scratch = %v", got, names(filepath.Dir(target)))
	}
}

func TestUnpackDownload(t *testing.T) {
	archive := build(t, "zip", []member{{name: "weights", body: "w"}})
	for _, tc := range []struct {
		name, want string
		handler    http.HandlerFunc
	}{
		{"forbidden", "archive S3 response: 403", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusForbidden) }},
		{"redirect", "archive S3 response: 302", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Location", "/elsewhere")
			w.WriteHeader(http.StatusFound)
		}},
		{"announced size", "larger than 1048576 bytes", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Length", "2000000")
			_, _ = w.Write(archive[:10])
		}},
		{"streamed size", "larger than 1048576 bytes", func(w http.ResponseWriter, _ *http.Request) {
			w.(http.Flusher).Flush()
			_, _ = w.Write(make([]byte, (1<<20)+1))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(tc.handler)
			defer server.Close()
			dir := t.TempDir()
			if err := unpack(t.Context(), server.URL+"/archive.zip", filepath.Join(dir, "m", "v1"), testLimits); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("unpack = %v, want %q", err, tc.want)
			}
			if !slices.Equal(names(dir), []string{"m"}) || len(names(filepath.Join(dir, "m"))) != 0 {
				t.Fatalf("scratch left behind: %v", names(dir))
			}
		})
	}
}

func TestUnpackStopsWhenCancelled(t *testing.T) {
	random := make([]byte, 64<<10)
	rand.New(rand.NewSource(1)).Read(random)
	archive := build(t, "tar.gz", []member{{name: "big.bin", body: string(random)}, {name: "after.txt", body: "after"}})
	started := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(archive[:len(archive)/2])
		w.(http.Flusher).Flush()
		close(started)
		<-r.Context().Done()
	}))
	defer server.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() {
		<-started
		cancel()
	}()
	dir := t.TempDir()
	target := filepath.Join(dir, "m", "v1")
	if err := unpack(ctx, server.URL+"/archive.tar.gz", target, testLimits); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled download = %v", err)
	}
	if !slices.Equal(names(dir), []string{"m"}) || len(names(filepath.Join(dir, "m"))) != 0 {
		t.Fatalf("scratch left behind: %v", names(dir))
	}
	cancelled, stop := context.WithCancel(t.Context())
	stop()
	dir = t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "upload"), archive, 0600); err != nil {
		t.Fatal(err)
	}
	target = filepath.Join(dir, "m", "v1")
	if err := unpack(cancelled, filepath.Join(dir, "upload"), target, testLimits); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled extraction = %v", err)
	}
	if !slices.Equal(names(dir), []string{"m", "upload"}) || len(names(filepath.Join(dir, "m"))) != 0 {
		t.Fatalf("scratch left behind: %v", names(dir))
	}
}

func TestUnpackAcceptsOrdinaryNames(t *testing.T) {
	// 17 components of 240 bytes and 16 separators make a path of 4096 bytes.
	component, last := strings.Repeat("d", 240), strings.Repeat("e", 240)
	deep := strings.Repeat(component+"/", 16) + last
	shallowTop := strings.Repeat("f", 200)
	shallow := shallowTop + "/" + strings.Repeat("g", 200)
	members := []member{
		{name: "100%.txt", body: "percent"}, {name: "report (final) #1 copy.txt", body: "spaces"},
		{name: "模型/权重.bin", body: "unicode"}, {name: "..hidden", body: "dot"},
		{name: shallow + "/deep.txt", body: "deep"}, {name: deep, body: "limit"},
	}
	for _, format := range []string{"tar.gz", "zip"} {
		t.Run(format, func(t *testing.T) {
			target, err := unpackBytes(t, build(t, format, members), testLimits)
			if err != nil {
				t.Fatalf("ordinary names: %v", err)
			}
			// os.Root walks component by component, so it also checks paths longer than PATH_MAX.
			root, err := os.OpenRoot(target)
			if err != nil {
				t.Fatal(err)
			}
			defer root.Close()
			for path, want := range map[string]string{
				"100%.txt": "percent", "report (final) #1 copy.txt": "spaces", "模型/权重.bin": "unicode", "..hidden": "dot",
				shallow + "/deep.txt": "deep", deep: "limit",
			} {
				file, err := root.Open(path)
				if err != nil {
					t.Fatalf("open %q: %v", path, err)
				}
				info, err := file.Stat()
				data, readErr := io.ReadAll(file)
				file.Close()
				if err != nil || readErr != nil || info.Mode().Perm() != 0644 || string(data) != want {
					t.Fatalf("%q = %q, %v, %v", path, data, info, err)
				}
			}
			directories := []string{"模型", shallow}
			for prefix, i := "", 0; i < 16; i++ {
				directories = append(directories, prefix+component)
				prefix += component + "/"
			}
			for _, dir := range directories {
				if info, err := root.Stat(dir); err != nil || !info.IsDir() || info.Mode().Perm() != 0755 {
					t.Fatalf("directory %q: %v, %v", dir, info, err)
				}
			}
			if !slices.Equal(names(target), []string{"..hidden", "100%.txt", component, shallowTop, "report (final) #1 copy.txt", "模型"}) {
				t.Fatalf("top level = %v", names(target))
			}
			if target, err := unpackBytes(t, build(t, format, []member{{name: deep + "x", body: "over"}}), testLimits); err == nil ||
				!strings.Contains(err.Error(), "unsafe archive entry path") {
				t.Fatalf("path over the limit = %v", err)
			} else if _, stat := os.Lstat(target); !errors.Is(stat, os.ErrNotExist) {
				t.Fatalf("published a path over the limit: %v", stat)
			}
		})
	}
}

func TestUnpackRejectsDirectoryPayload(t *testing.T) {
	carrying := build(t, "zip", []member{{name: "qdirxq", body: "hello", store: true}})
	carrying = bytes.ReplaceAll(carrying, []byte("qdirxq"), []byte("qdirx/"))
	typeGuard := byte('5')
	cases := []struct {
		name, want string
		archives   map[string][]byte
	}{
		{"directory with bytes", "carries data", map[string][]byte{
			"zip": carrying,
			"tar.gz": gzipBytes(t, patchTar(t, member{name: "xdirx", body: "hello"}, func(block []byte) {
				copy(block, "xdir/")
				block[156] = typeGuard
			})),
		}},
		{"tar file named as a directory", "carries data", map[string][]byte{
			"tar.gz": gzipBytes(t, patchTar(t, member{name: "xfilx", body: "hello"}, func(block []byte) { copy(block, "xdir/") })),
		}},
		{"directory entry over a file", "not a directory", map[string][]byte{
			"zip":    build(t, "zip", []member{{name: "file", body: "x"}, {name: "file/"}}),
			"tar.gz": build(t, "tar.gz", []member{{name: "file", body: "x"}, {name: "file/"}}),
		}},
	}
	for _, tc := range cases {
		for _, format := range []string{"zip", "tar.gz"} {
			archive, ok := tc.archives[format]
			if !ok {
				continue
			}
			t.Run(format+"/"+tc.name, func(t *testing.T) {
				target, err := unpackBytes(t, archive, testLimits)
				if err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("unpack = %v, want an error containing %q", err, tc.want)
				}
				if _, stat := os.Lstat(target); !errors.Is(stat, os.ErrNotExist) || len(names(filepath.Dir(target))) != 0 {
					t.Fatalf("published: %v, scratch %v", stat, names(filepath.Dir(target)))
				}
			})
		}
	}
}

func gzipBytes(t *testing.T, raw []byte) []byte {
	t.Helper()
	var compressed bytes.Buffer
	w := gzip.NewWriter(&compressed)
	if _, err := w.Write(raw); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return compressed.Bytes()
}

func TestUnpackCountsEachOutputEntryOnce(t *testing.T) {
	// Each list creates three or two entries below the version: a, a/b, file and a, file.
	for _, tc := range []struct {
		members []member
		entries int
	}{
		{[]member{{name: "a/"}, {name: "a/b/"}, {name: "a/b/file", body: "x"}}, 3},
		{[]member{{name: "a/"}, {name: "a/"}, {name: "a/file", body: "x"}}, 2},
	} {
		for _, format := range []string{"zip", "tar.gz"} {
			archive := build(t, format, tc.members)
			if _, err := unpackBytes(t, archive, UnpackLimits{ArchiveBytes: 1 << 20, UnpackedBytes: 1 << 20, Entries: tc.entries}); err != nil {
				t.Fatalf("%s: %d output entries against a limit of %d: %v", format, tc.entries, tc.entries, err)
			}
			_, err := unpackBytes(t, archive, UnpackLimits{ArchiveBytes: 1 << 20, UnpackedBytes: 1 << 20, Entries: tc.entries - 1})
			if err == nil || !strings.Contains(err.Error(), "files and directories") {
				t.Fatalf("%s: one entry over the limit = %v", format, err)
			}
		}
	}
}

func TestPublishPreservesDestination(t *testing.T) {
	dir := t.TempDir()
	work := filepath.Join(dir, ".unpack-v1")
	staging, target, previous := filepath.Join(work, "data"), filepath.Join(dir, "v1"), filepath.Join(work, "previous")
	if err := os.MkdirAll(work, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(target, 0755); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(target)
	if err != nil {
		t.Fatal(err)
	}
	if err := publish(filepath.Join(work, "missing"), target, previous); err == nil {
		t.Fatal("published a missing tree")
	}
	// The same empty directory is in place whether rename refused it and the swap was undone or not.
	after, err := os.Stat(target)
	if err != nil || !os.SameFile(before, after) {
		t.Fatalf("empty destination lost: %v", err)
	}
	if _, err := os.Lstat(previous); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("previous destination left behind: %v", err)
	}
	// A destination that received a file while the tree was extracted is left as it is.
	kept := filepath.Join(target, "kept")
	if err := os.WriteFile(kept, []byte("kept"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := publish(staging, target, previous); err == nil || !strings.Contains(err.Error(), "already contains files") {
		t.Fatalf("populated destination = %v", err)
	}
	if data, err := os.ReadFile(kept); err != nil || string(data) != "kept" {
		t.Fatalf("populated destination changed: %q, %v", data, err)
	}
	// Once it is empty again it gives way to the finished tree.
	os.Remove(kept)
	if err := os.MkdirAll(filepath.Join(staging, "model"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(staging, "model", "weights"), []byte("w"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := publish(staging, target, previous); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"./": "0755", "model/": "0755", "model/weights": "0644 w"}
	if got := listing(t, target); !maps.Equal(got, want) {
		t.Fatalf("tree = %v, want %v", got, want)
	}
	if _, err := os.Lstat(previous); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("previous destination left behind: %v", err)
	}
}

func TestSwapKeepsPreviousDestination(t *testing.T) {
	dir := t.TempDir()
	work := filepath.Join(dir, ".unpack-v1")
	staging, target, previous := filepath.Join(work, "data"), filepath.Join(dir, "v1"), filepath.Join(work, "previous")
	tree := func() {
		if err := os.MkdirAll(filepath.Join(staging, "model"), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(staging, "model", "weights"), []byte("w"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	empty := func() os.FileInfo {
		if err := os.Mkdir(target, 0755); err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(target)
		if err != nil {
			t.Fatal(err)
		}
		return info
	}
	// The empty destination steps aside for the tree.
	old := empty()
	tree()
	if err := swap(staging, target, previous); err != nil {
		t.Fatal(err)
	}
	if got := listing(t, target); !maps.Equal(got, map[string]string{"./": "0755", "model/": "0755", "model/weights": "0644 w"}) {
		t.Fatalf("tree = %v", got)
	}
	if moved, err := os.Stat(previous); err != nil || !os.SameFile(old, moved) {
		t.Fatalf("previous destination = %v, %v", moved, err)
	}
	// When the tree does not arrive, the same destination returns.
	for _, dir := range []string{target, previous} {
		if err := os.RemoveAll(dir); err != nil {
			t.Fatal(err)
		}
	}
	old = empty()
	if err := swap(filepath.Join(work, "missing"), target, previous); err == nil {
		t.Fatal("swapped in a missing tree")
	}
	if back, err := os.Stat(target); err != nil || !os.SameFile(old, back) {
		t.Fatalf("destination not put back: %v", err)
	}
	if _, err := os.Lstat(previous); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("previous destination left behind: %v", err)
	}
	// When it cannot return, it stays where the next attempt finds it.
	if err := os.Mkdir(previous, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(target, "file"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := undoSwap(previous, target); err == nil || !strings.Contains(err.Error(), "kept at "+previous) {
		t.Fatalf("failed undo = %v", err)
	}
	if info, err := os.Stat(previous); err != nil || !info.IsDir() {
		t.Fatalf("previous destination lost on a failed undo: %v", err)
	}
}

func TestSettlePreviousDestination(t *testing.T) {
	target, previous := filepath.Join(t.TempDir(), "v1"), filepath.Join(t.TempDir(), "work", "previous")
	if err := settlePrevious(target, previous); err != nil {
		t.Fatalf("nothing to settle: %v", err)
	}
	// The tree never arrived: the previous destination returns.
	if err := os.MkdirAll(previous, 0755); err != nil {
		t.Fatal(err)
	}
	old, err := os.Stat(previous)
	if err != nil {
		t.Fatal(err)
	}
	if err := settlePrevious(target, previous); err != nil {
		t.Fatal(err)
	}
	if back, err := os.Stat(target); err != nil || !os.SameFile(old, back) {
		t.Fatalf("previous destination not restored: %v", err)
	}
	// The tree is in place: the previous destination is dropped.
	if err := os.Mkdir(previous, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(target, "model"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := settlePrevious(target, previous); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(previous); !errors.Is(err, os.ErrNotExist) || len(names(target)) != 1 {
		t.Fatalf("previous destination = %v, tree = %v", err, names(target))
	}
}

func TestUnpackSettlesInterruptedSwap(t *testing.T) {
	dir := t.TempDir()
	upload := filepath.Join(dir, "upload")
	if err := os.WriteFile(upload, build(t, "zip", []member{{name: "weights", body: "w"}}), 0600); err != nil {
		t.Fatal(err)
	}
	parent := filepath.Join(dir, "models", "m")
	target, previous := filepath.Join(parent, "v1"), filepath.Join(parent, ".unpack-v1", "previous")
	// The attempt stopped after the empty destination moved aside and before the tree arrived.
	if err := os.MkdirAll(filepath.Join(parent, ".unpack-v1", "data", "leftover"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(previous, 0755); err != nil {
		t.Fatal(err)
	}
	if err := unpack(t.Context(), upload, target, testLimits); err != nil {
		t.Fatalf("attempt after an interrupted swap: %v", err)
	}
	if got := listing(t, target); !maps.Equal(got, map[string]string{"./": "0755", "weights": "0644 w"}) || !slices.Equal(names(parent), []string{"v1"}) {
		t.Fatalf("tree = %v, work = %v", got, names(parent))
	}
	// The attempt stopped after the tree arrived: the next one drops what it left and leaves the version alone.
	if err := os.MkdirAll(previous, 0755); err != nil {
		t.Fatal(err)
	}
	if err := unpack(t.Context(), upload, target, testLimits); err == nil || !strings.Contains(err.Error(), "already contains files") {
		t.Fatalf("second attempt = %v", err)
	}
	if !slices.Equal(names(parent), []string{"v1"}) {
		t.Fatalf("work after a finished swap = %v", names(parent))
	}
}

// rawEntry writes a one-entry zip with explicit header fields, for directory
// entries that no sound writer produces. The entry is the directory "dir/".
type rawEntry struct {
	method, flags uint16
	checksum      uint32 // CRC-32 in both headers
	stored        []byte // stored bytes
	claimed       uint32 // uncompressed size in both headers
	descriptor    []byte // data descriptor that follows the stored bytes
	localExtra    []byte
}

func (e rawEntry) bytes() []byte {
	var b bytes.Buffer
	word := func(values ...uint32) {
		for _, value := range values {
			_ = binary.Write(&b, binary.LittleEndian, value)
		}
	}
	half := func(values ...uint16) {
		for _, value := range values {
			_ = binary.Write(&b, binary.LittleEndian, value)
		}
	}
	const name = "dir/"
	word(0x04034b50)
	half(20, e.flags, e.method, 0, 0x21)
	word(e.checksum, uint32(len(e.stored)), e.claimed)
	half(uint16(len(name)), uint16(len(e.localExtra)))
	b.WriteString(name)
	b.Write(e.localExtra)
	b.Write(e.stored)
	b.Write(e.descriptor)
	directory := b.Len()
	word(0x02014b50)
	half(3<<8|20, 20, e.flags, e.method, 0, 0x21)
	word(e.checksum, uint32(len(e.stored)), e.claimed)
	half(uint16(len(name)), 0, 0, 0, 0)
	word(uint32(unix.S_IFDIR|0755)<<16, 0)
	b.WriteString(name)
	directorySize := b.Len() - directory
	word(0x06054b50)
	half(0, 0, 1, 1)
	word(uint32(directorySize), uint32(directory))
	half(0)
	return b.Bytes()
}

func littleEndian(values ...uint32) []byte {
	var b bytes.Buffer
	for _, value := range values {
		_ = binary.Write(&b, binary.LittleEndian, value)
	}
	return b.Bytes()
}

func deflateBytes(t *testing.T, plain []byte) []byte {
	t.Helper()
	var b bytes.Buffer
	w, err := flate.NewWriter(&b, flate.DefaultCompression)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(plain); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestUnpackChecksStoredDirectories(t *testing.T) {
	// Python and Java writers store a directory as the Deflate stream of no bytes.
	empty := []byte{0x03, 0x00}
	streamed := rawEntry{method: zip.Deflate, flags: 0x8, stored: empty, descriptor: littleEndian(0, 2, 0)}.bytes()
	binary.LittleEndian.PutUint32(streamed[18:], 0)
	zip64 := func(extra, descriptor []byte) []byte {
		archive := rawEntry{method: zip.Deflate, flags: 0x8, stored: empty, localExtra: extra, descriptor: descriptor}.bytes()
		binary.LittleEndian.PutUint16(archive[4:], 45)
		binary.LittleEndian.PutUint32(archive[18:], 0xffffffff)
		binary.LittleEndian.PutUint32(archive[22:], 0xffffffff)
		return archive
	}
	zip64Extra := littleEndian(0x00100001, 0, 0, 0, 0)
	for name, archive := range map[string][]byte{
		"stored without data":     rawEntry{}.bytes(),
		"deflate empty stream":    rawEntry{method: zip.Deflate, stored: empty}.bytes(),
		"deflate empty block":     rawEntry{method: zip.Deflate, stored: []byte{1, 0, 0, 0xff, 0xff}}.bytes(),
		"descriptor":              rawEntry{method: zip.Deflate, flags: 0x8, stored: empty, descriptor: littleEndian(0x08074b50, 0, 2, 0)}.bytes(),
		"descriptor unsigned":     rawEntry{flags: 0x8, descriptor: littleEndian(0, 0, 0)}.bytes(),
		"descriptor without data": rawEntry{flags: 0x8, descriptor: littleEndian(0x08074b50, 0, 0, 0)}.bytes(),
		"streamed descriptor":     streamed,
		"ZIP64 descriptor":        zip64(zip64Extra, littleEndian(0x08074b50, 0, 2, 0, 0, 0)),
	} {
		target, err := unpackBytes(t, archive, testLimits)
		if info, stat := os.Stat(filepath.Join(target, "dir")); err != nil || stat != nil || !info.IsDir() {
			t.Fatalf("%s: directory = %v, %v, %v", name, info, err, stat)
		}
	}
	for name, archive := range map[string][]byte{
		"ZIP64 descriptor high bits": zip64(zip64Extra, littleEndian(0, 2, 0, 0, 1)),
		"ZIP64 local size mismatch":  zip64(littleEndian(0x00100001, 0, 0, 3, 0), littleEndian(0, 2, 0, 0, 0)),
	} {
		t.Run(name, func(t *testing.T) {
			target, err := unpackBytes(t, archive, testLimits)
			if err == nil || !strings.Contains(err.Error(), "size") {
				t.Fatalf("unpack = %v, want size mismatch", err)
			}
			if _, stat := os.Lstat(target); !errors.Is(stat, os.ErrNotExist) || len(names(filepath.Dir(target))) != 0 {
				t.Fatalf("published: %v, work %v", stat, names(filepath.Dir(target)))
			}
		})
	}
	for _, tc := range []struct {
		name, want string
		entry      rawEntry
	}{
		{"checksum of data", "declares a checksum of data", rawEntry{checksum: 1}},
		{"declared size", "carries data", rawEntry{claimed: 1}},
		{"stored bytes", "carries data", rawEntry{stored: []byte("abc")}},
		{"stream of data", "carries data", rawEntry{method: zip.Deflate, stored: deflateBytes(t, []byte("hello"))}},
		{"trailing bytes", "carries data", rawEntry{method: zip.Deflate, stored: append(empty, 0)}},
		{"cut stream", "unexpected EOF", rawEntry{method: zip.Deflate, stored: empty[:1]}},
		{"missing stream", "not a valid zip file", rawEntry{method: zip.Deflate}},
		{"descriptor checksum", "another checksum", rawEntry{method: zip.Deflate, flags: 0x8, stored: empty, descriptor: littleEndian(0x08074b50, 7, 2, 0)}},
		{"descriptor compressed size", "descriptor size", rawEntry{method: zip.Deflate, flags: 0x8, stored: empty, descriptor: littleEndian(0, 3, 0)}},
		{"descriptor uncompressed size", "descriptor size", rawEntry{flags: 0x8, descriptor: littleEndian(0x08074b50, 0, 0, 1)}},
		{"unknown method", "algorithm", rawEntry{method: 12, stored: []byte("x")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			target, err := unpackBytes(t, tc.entry.bytes(), testLimits)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("unpack = %v, want an error containing %q", err, tc.want)
			}
			if _, stat := os.Lstat(target); !errors.Is(stat, os.ErrNotExist) || len(names(filepath.Dir(target))) != 0 {
				t.Fatalf("published: %v, work %v", stat, names(filepath.Dir(target)))
			}
		})
	}
}

func TestUnpackChecksDirectoryLocalHeader(t *testing.T) {
	for _, tc := range []struct {
		name   string
		offset int
	}{
		{"CRC", 14},
		{"compressed size", 18},
		{"uncompressed size", 22},
		{"name", 30},
	} {
		t.Run(tc.name, func(t *testing.T) {
			archive := rawEntry{}.bytes()
			binary.LittleEndian.PutUint32(archive[tc.offset:], 1)
			target, err := unpackBytes(t, archive, testLimits)
			if err == nil || !strings.Contains(err.Error(), "local header") {
				t.Fatalf("unpack = %v, want local header error", err)
			}
			if _, stat := os.Lstat(target); !errors.Is(stat, os.ErrNotExist) || len(names(filepath.Dir(target))) != 0 {
				t.Fatalf("published: %v, work %v", stat, names(filepath.Dir(target)))
			}
		})
	}
}

func TestUnpackLocatesDirectoryLocalHeader(t *testing.T) {
	archive := rawEntry{}.bytes()
	end := len(archive) - 22
	le := binary.LittleEndian
	directorySize := le.Uint32(archive[end+12:])
	directoryOffset := le.Uint32(archive[end+16:])
	extended := littleEndian(0x06064b50, 44, 0, 45<<16|45, 0, 0, 1, 0, 1, 0, directorySize, 0, directoryOffset, 0)
	locator := littleEndian(0x07064b50, 0, uint32(end), 0, 1)
	endRecord := slices.Clone(archive[end:])
	le.PutUint32(endRecord[16:], 0xffffffff)
	for name, fixture := range map[string][]byte{
		"archive prefix":     append([]byte("PKprefix"), archive...),
		"zero base fallback": bytes.Join([][]byte{archive[:end], []byte("padding"), archive[end:]}, nil),
		"ZIP64 end record":   bytes.Join([][]byte{archive[:end], extended, locator, endRecord}, nil),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := zip.NewReader(bytes.NewReader(fixture), int64(len(fixture))); err != nil {
				t.Fatalf("archive/zip rejected fixture: %v", err)
			}
			target, err := unpackBytes(t, fixture, testLimits)
			if err != nil {
				t.Fatal(err)
			}
			if got := names(target); !slices.Equal(got, []string{"dir"}) {
				t.Fatalf("directory tree = %v", got)
			}
		})
	}
}

func TestWriteDownloadCreatesParents(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	for _, name := range []string{"a/b/c.txt", "a/b/d.txt", "top"} {
		if err := writeDownload(root, name, strings.NewReader(name)); err != nil {
			t.Fatal(err)
		}
	}
	got := listing(t, root.Name())
	delete(got, "./")
	want := map[string]string{
		"a/": "0755", "a/b/": "0755",
		"a/b/c.txt": "0644 a/b/c.txt", "a/b/d.txt": "0644 a/b/d.txt", "top": "0644 top",
	}
	if !maps.Equal(got, want) {
		t.Fatalf("tree = %v, want %v", got, want)
	}
	// A file in the way of a directory is refused instead of being followed by a failed write.
	if err := writeDownload(root, "top/child", strings.NewReader("child")); err == nil || !strings.Contains(err.Error(), "not a directory") {
		t.Fatalf("directory below a file = %v", err)
	}
}
