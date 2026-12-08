package storage

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestBrowse(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "run"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "run", "README"), []byte("hello"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("..", filepath.Join(root, "run", "escape")); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"../README", "/etc/passwd", "escape/README"} {
		if _, err := Browse(root, "run", p, true, 0); err == nil {
			t.Errorf("accepted %q", p)
		}
	}
	page, err := Browse(root, "run", "", false, 0)
	if err != nil || len(page.Entries) != 1 || page.Entries[0].Name != "README" {
		t.Fatalf("list: %+v, %v", page, err)
	}
	file, err := Browse(root, "run", "README", true, 0)
	if err != nil || file.Text != "hello" {
		t.Fatalf("preview: %+v, %v", file, err)
	}
}

// TestBrowseHardLinkDedup keeps the published-volume hardlink dedup visible: CopyArtifact
// hardlinks files unchanged since the previous approved version, and both versions must list
// and preview every file regardless of the shared inode.
func TestBrowseHardLinkDedup(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "source")
	for _, v := range []string{"v1", "v2"} {
		if err := os.MkdirAll(filepath.Join(source, v), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(source, v, "same.txt"), []byte("hello"), 0644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(source, v, v+".txt"), []byte(v), 0644); err != nil {
			t.Fatal(err)
		}
	}
	publish := filepath.Join(root, "pub")
	if _, err := CopyArtifact(filepath.Join(source, "v1"), ".", filepath.Join(publish, "v1"), ""); err != nil {
		t.Fatal(err)
	}
	if _, err := CopyArtifact(filepath.Join(source, "v2"), ".", filepath.Join(publish, "v2"), filepath.Join(publish, "v1")); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(filepath.Join(publish, "v2", "same.txt")); err != nil || info.Sys().(*syscall.Stat_t).Nlink != 2 {
		t.Fatalf("v2 same.txt did not dedup onto v1: nlink=%d, %v", info.Sys().(*syscall.Stat_t).Nlink, err)
	}
	for _, v := range []string{"v1", "v2"} {
		page, err := Browse(publish, v, "", false, 0)
		if err != nil || len(page.Entries) != 2 {
			t.Fatalf("%s listing: %+v, %v", v, page, err)
		}
		preview, err := Browse(publish, v, "same.txt", true, 0)
		if err != nil || preview.Text != "hello" {
			t.Fatalf("%s preview of the deduplicated file: %+v, %v", v, preview, err)
		}
	}
}

func TestBrowseLimits(t *testing.T) {
	root := t.TempDir()
	for i := range browseScanLimit + 1 {
		if err := os.WriteFile(filepath.Join(root, fmt.Sprintf("%04d", i)), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := Browse(root, ".", "", false, 0); err == nil {
		t.Fatal("accepted oversized directory")
	}
	if err := os.Remove(filepath.Join(root, "2000")); err != nil {
		t.Fatal(err)
	}
	page, err := Browse(root, ".", "", false, 0)
	if err != nil || len(page.Entries) != 50 || page.Next != 50 {
		t.Fatalf("first page: %+v, %v", page, err)
	}
	page, err = Browse(root, ".", "", false, page.Next)
	if err != nil || len(page.Entries) != 50 || page.Entries[0].Name != "0050" {
		t.Fatalf("second page: %+v, %v", page, err)
	}
	if err := os.WriteFile(filepath.Join(root, "0000"), make([]byte, browsePreviewLimit+1), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Browse(root, ".", "0000", true, 0); err == nil {
		t.Fatal("accepted oversized preview")
	}
	if err := os.WriteFile(filepath.Join(root, "0000"), []byte{0xff}, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Browse(root, ".", "0000", true, 0); err == nil {
		t.Fatal("accepted binary preview")
	}
}

func BenchmarkBrowseFirstPage(b *testing.B) {
	root := b.TempDir()
	for i := range browseScanLimit {
		if err := os.WriteFile(filepath.Join(root, fmt.Sprintf("%04d", i)), nil, 0600); err != nil {
			b.Fatal(err)
		}
	}
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			p, err := Browse(root, ".", "", false, 0)
			if err != nil || len(p.Entries) != 50 {
				b.Error("could not list first page", err)
			}
		}
	})
}
