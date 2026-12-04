package storage

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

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
		archive := tar.NewWriter(compressed)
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
		if err := errors.Join(archive.Close(), compressed.Close()); err != nil {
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
		{"long path", "unsafe archive entry path", both, []member{{name: strings.Repeat("a", 1100)}}, nil},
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
		{"one entry over", pair, UnpackLimits{ArchiveBytes: 1 << 20, UnpackedBytes: 10, Entries: 1}, "more than 1 entries"},
		{"implicit directories count", nested, UnpackLimits{ArchiveBytes: 1 << 20, UnpackedBytes: 10, Entries: 4}, ""},
		{"implicit directories over", nested, UnpackLimits{ArchiveBytes: 1 << 20, UnpackedBytes: 10, Entries: 3}, "more than 3 entries"},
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

func TestUnpackRemovesStaleScratch(t *testing.T) {
	dir := t.TempDir()
	parent := filepath.Join(dir, "models", "m")
	stale, live := filepath.Join(parent, ".unpack-v1-deadbeef"), filepath.Join(parent, ".unpack-v2-cafebabe")
	for _, scratch := range []string{stale, live} {
		if err := os.MkdirAll(scratch, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(scratch, "data"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := unpack(t.Context(), filepath.Join(dir, "missing"), filepath.Join(parent, "v1"), testLimits); err == nil {
		t.Fatal("unpacked a missing archive")
	}
	if !slices.Equal(names(parent), []string{".unpack-v2-cafebabe"}) {
		t.Fatalf("scratch of the failed version kept: %v", names(parent))
	}
	if err := os.WriteFile(filepath.Join(dir, "upload"), build(t, "zip", []member{{name: "weights", body: "w"}}), 0600); err != nil {
		t.Fatal(err)
	}
	if err := unpack(t.Context(), filepath.Join(dir, "upload"), filepath.Join(parent, "v1"), testLimits); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(names(parent), []string{".unpack-v2-cafebabe", "v1"}) {
		t.Fatalf("scratch after retry = %v", names(parent))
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
}
