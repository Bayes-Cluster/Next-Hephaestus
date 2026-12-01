package main

import (
	"archive/tar"
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/fsnotify/fsnotify"
)

func TestSyncFiltersGitignoreAndSendsChanges(t *testing.T) {
	root := t.TempDir()
	writeFile := func(name, contents string) {
		t.Helper()
		file := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(file), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(contents), 0644); err != nil {
			t.Fatal(err)
		}
	}
	writeFile(".gitignore", "*.log\n!keep.log\n")
	writeFile(".git/config", "ignored local metadata")
	writeFile("drop.log", "ignored")
	writeFile("keep.log", "unignored")
	writeFile("src/.gitignore", "/build/\n")
	writeFile("src/build/output", "nested ignore")
	writeFile("src/script.sh", "echo src")
	if err := os.Symlink("src/script.sh", filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	workspace, err := openSyncSource(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	defer workspace.Close()
	archive, baseline, count, err := workspace.changes(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	readFiles := func(archive []byte) map[string]string {
		t.Helper()
		files := map[string]string{}
		reader := tar.NewReader(bytes.NewReader(archive))
		for {
			header, err := reader.Next()
			if err == io.EOF {
				return files
			}
			if err != nil {
				t.Fatal(err)
			}
			data, err := io.ReadAll(reader)
			if err != nil {
				t.Fatal(err)
			}
			files[header.Name] = string(data)
		}
	}
	want := map[string]string{".gitignore": "*.log\n!keep.log\n", "keep.log": "unignored", "src/.gitignore": "/build/\n", "src/script.sh": "echo src"}
	if files := readFiles(archive); count != 4 || !reflect.DeepEqual(files, want) {
		t.Fatalf("initial archive (%d files) = %v", count, files)
	}
	writeFile("src/script.sh", "echo changed")
	writeFile("src/new.txt", "new")
	archive, _, count, err = workspace.changes(context.Background(), baseline)
	if err != nil {
		t.Fatal(err)
	}
	want = map[string]string{"src/script.sh": "echo changed", "src/new.txt": "new"}
	if files := readFiles(archive); count != 2 || !reflect.DeepEqual(files, want) {
		t.Fatalf("incremental archive (%d files) = %v", count, files)
	}
}

func TestSyncWatchEvents(t *testing.T) {
	root := t.TempDir()
	source, err := openSyncSource(t.Context(), root)
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	watcher, err := fsnotify.NewWatcher()
	if err != nil {
		t.Fatal(err)
	}
	defer watcher.Close()
	if err := source.watchDirectories(watcher); err != nil {
		t.Fatal(err)
	}
	events, failures := syncWatchEvents(t.Context(), watcher)
	select {
	case <-events:
		t.Fatal("unexpected event on idle workspace")
	case err := <-failures:
		t.Fatal(err)
	case <-time.After(50 * time.Millisecond):
	}
	if err := os.WriteFile(filepath.Join(root, "new"), []byte("data"), 0644); err != nil {
		t.Fatal(err)
	}
	select {
	case <-events:
	case err := <-failures:
		t.Fatal(err)
	case <-time.After(5 * time.Second):
		t.Fatal("missing workspace event")
	}
}

func TestSyncDeletesOnlyUnignoredPaths(t *testing.T) {
	root := t.TempDir()
	source, err := openSyncSource(t.Context(), root)
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	if err := os.WriteFile(filepath.Join(root, ".gitignore"), []byte("ignored\n"), 0644); err != nil {
		t.Fatal(err)
	}
	uploaded := map[string]bool{"ignored": true, "tracked": true}
	deleted, err := source.deletedFiles(t.Context(), uploaded, nil)
	if err != nil || !reflect.DeepEqual(deleted, []string{"tracked"}) {
		t.Fatalf("deleted paths = %v, %v, want [tracked]", deleted, err)
	}
}
