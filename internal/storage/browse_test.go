package storage

import (
	"fmt"
	"os"
	"path/filepath"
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

func TestBrowseHardLinks(t *testing.T) {
	root := t.TempDir()
	file := filepath.Join(root, "fixture.txt")
	if err := os.WriteFile(file, []byte("synthetic fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(file, filepath.Join(root, "alias.txt")); err != nil {
		t.Fatal(err)
	}
	page, err := Browse(root, ".", "", false, 0)
	if err != nil || len(page.Entries) != 0 {
		t.Fatalf("listing returned multiply linked files: %+v, %v", page, err)
	}
	if _, err := Browse(root, ".", "fixture.txt", true, 0); err == nil {
		t.Fatal("preview accepted a multiply linked file")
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
