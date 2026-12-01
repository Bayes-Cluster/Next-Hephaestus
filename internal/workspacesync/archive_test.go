package workspacesync

import (
	"archive/tar"
	"bytes"
	"io"
	"testing"
)

func TestArchiveRejectsUnsafeEntries(t *testing.T) {
	for _, item := range []tar.Header{
		{Name: "../outside", Typeflag: tar.TypeReg},
		{Name: "src/../../outside", Typeflag: tar.TypeReg},
		{Name: "/tmp/outside", Typeflag: tar.TypeReg},
		{Name: `src\..\outside`, Typeflag: tar.TypeReg},
		{Name: "file", Linkname: "../outside", Typeflag: tar.TypeSymlink},
		{Name: "file", Linkname: "../outside", Typeflag: tar.TypeLink},
		{Name: ".git/config", Typeflag: tar.TypeReg},
	} {
		t.Run(item.Name+string(item.Typeflag), func(t *testing.T) {
			var input bytes.Buffer
			writer := tar.NewWriter(&input)
			if err := writer.WriteHeader(&item); err != nil {
				t.Fatal(err)
			}
			if err := writer.Close(); err != nil {
				t.Fatal(err)
			}
			if _, err := CopyArchive(io.Discard, &input); err == nil {
				t.Fatal("accepted unsafe archive entry")
			}
		})
	}
}

func TestArchiveSanitizesFileMetadata(t *testing.T) {
	var input, output bytes.Buffer
	writer := tar.NewWriter(&input)
	if err := writer.WriteHeader(&tar.Header{Name: "src/main", Mode: 07777, Uid: 1000, Gid: 1000, Size: 3}); err != nil {
		t.Fatal(err)
	}
	_, _ = writer.Write([]byte("abc"))
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if count, err := CopyArchive(&output, &input); err != nil || count != 1 {
		t.Fatalf("archive count %d, error %v", count, err)
	}
	reader := tar.NewReader(&output)
	header, err := reader.Next()
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(reader)
	if err != nil || header.Name != "upload/src/main" || header.Uid != 0 || header.Gid != 0 || header.Mode != 0755 || string(body) != "abc" {
		t.Fatalf("header %+v, content %q, error %v", header, body, err)
	}
}

func TestWorkspaceDestination(t *testing.T) {
	for _, bad := range []string{"/workspace/../tmp", "/workspace-other", "/workspace//src", "workspace", "/workspace/.git", "/workspace/src/.."} {
		if _, err := Destination(bad); err == nil {
			t.Errorf("accepted destination %q", bad)
		}
	}
	if dst, err := Destination("/workspace/src"); err != nil || dst != "/workspace/src" {
		t.Fatalf("destination %q, error %v", dst, err)
	}
}
