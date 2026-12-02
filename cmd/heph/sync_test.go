package main

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	heph "github.com/Bayes-Cluster/Next-Hephaestus/internal/client"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/workspacesync"
	"github.com/fsnotify/fsnotify"
	"github.com/spf13/cobra"
)

func TestSyncJSON(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "file"), []byte("data"), 0644); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	root := &cobra.Command{Use: "heph"}
	root.PersistentFlags().Bool("json", false, "")
	root.AddCommand(syncCommand(func() (*heph.Client, error) {
		return heph.NewClient(server.URL, nil)
	}))
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetArgs([]string{"--json", "sync", "pod", dir})
	if err := root.ExecuteContext(t.Context()); err != nil {
		t.Fatal(err)
	}
	var result map[string]int
	if err := json.Unmarshal(out.Bytes(), &result); err != nil || !reflect.DeepEqual(result, map[string]int{"synced": 1, "deleted": 0}) {
		t.Fatalf("sync JSON = %q, error = %v", out.String(), err)
	}
}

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
	workspace, err := workspacesync.OpenSource(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	defer workspace.Close()
	archive, baseline, count, err := workspace.Changes(context.Background(), nil)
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
	archive, _, count, err = workspace.Changes(context.Background(), baseline)
	if err != nil {
		t.Fatal(err)
	}
	want = map[string]string{"src/script.sh": "echo changed", "src/new.txt": "new"}
	if files := readFiles(archive); count != 2 || !reflect.DeepEqual(files, want) {
		t.Fatalf("incremental archive (%d files) = %v", count, files)
	}
}

func TestSyncWatchIgnoresDirectories(t *testing.T) {
	root := t.TempDir()
	source, err := workspacesync.OpenSource(t.Context(), root)
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	watcher, err := fsnotify.NewWatcher()
	if err != nil {
		t.Fatal(err)
	}
	defer watcher.Close()
	if err := os.MkdirAll(filepath.Join(root, "build", "nested"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := watchDirectories(t.Context(), source, watcher); err != nil {
		t.Fatal(err)
	}
	build := filepath.Join(source.Root().Name(), "build")
	if !slices.Contains(watcher.WatchList(), build) {
		t.Fatal("missing build watch before ignore rule")
	}
	examples := filepath.Join(source.Root().Name(), "examples")
	if err := os.Mkdir(examples, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(examples, "keep-new.txt"), []byte("data"), 0644); err != nil {
		t.Fatal(err)
	}
	rules := "/build/\nexamples/*\n!examples/keep-*.txt\n"
	if err := os.WriteFile(filepath.Join(root, ".gitignore"), []byte(rules), 0644); err != nil {
		t.Fatal(err)
	}
	if err := watchDirectories(t.Context(), source, watcher); err != nil {
		t.Fatal(err)
	}
	want := []string{source.Root().Name(), examples}
	if got := watcher.WatchList(); !reflect.DeepEqual(slices.Sorted(slices.Values(got)), want) {
		t.Fatalf("watches = %v, want %v", got, want)
	}
}

func TestSyncWatchEvents(t *testing.T) {
	root := t.TempDir()
	source, err := workspacesync.OpenSource(t.Context(), root)
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	watcher, err := fsnotify.NewWatcher()
	if err != nil {
		t.Fatal(err)
	}
	defer watcher.Close()
	if err := watchDirectories(t.Context(), source, watcher); err != nil {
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
	source, err := workspacesync.OpenSource(t.Context(), root)
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	if err := os.WriteFile(filepath.Join(root, ".gitignore"), []byte("ignored\n"), 0644); err != nil {
		t.Fatal(err)
	}
	uploaded := map[string]bool{"ignored": true, "tracked": true}
	deleted, err := deletedFiles(t.Context(), source, uploaded, nil)
	if err != nil || !reflect.DeepEqual(deleted, []string{"tracked"}) {
		t.Fatalf("deleted paths = %v, %v, want [tracked]", deleted, err)
	}
}
