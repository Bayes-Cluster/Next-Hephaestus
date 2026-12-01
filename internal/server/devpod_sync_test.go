package server

import (
	"archive/tar"
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/workspacesync"
)

func TestWorkspaceUnpackReplacesFile(t *testing.T) {
	workspace, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(workspace, "file")
	if err := os.WriteFile(target, []byte("old"), 0644); err != nil {
		t.Fatal(err)
	}
	var archive bytes.Buffer
	writer := tar.NewWriter(&archive)
	if err := writer.WriteHeader(&tar.Header{Name: "file", Mode: 0644, Size: 3}); err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Write([]byte("new")); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	run := func() ([]byte, error) {
		command := exec.CommandContext(t.Context(), "/bin/sh", "-eu", "-c", unpackWorkspace, "heph-sync", workspace, workspace)
		var sanitized bytes.Buffer
		if _, err := workspacesync.CopyArchive(&sanitized, bytes.NewReader(archive.Bytes())); err != nil {
			t.Fatal(err)
		}
		command.Stdin = &sanitized
		return command.CombinedOutput()
	}
	if output, err := run(); err != nil {
		t.Fatalf("replace file: %v: %s", err, output)
	}
	if contents, err := os.ReadFile(target); err != nil || string(contents) != "new" {
		t.Fatalf("target = %q, %v", contents, err)
	}
	if err := os.Remove(target); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(target, 0755); err != nil {
		t.Fatal(err)
	}
	if output, err := run(); err == nil {
		t.Fatalf("directory conflict succeeded: %s", output)
	}
}

func TestWorkspaceUnpackDeletesOnlyRequestedFile(t *testing.T) {
	workspace, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"delete me\n", "keep"} {
		if err := os.WriteFile(filepath.Join(workspace, name), []byte("existing"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	var input, sanitized bytes.Buffer
	writer := tar.NewWriter(&input)
	for _, name := range []string{"delete me\n", "missing/child"} {
		if err := writer.WriteHeader(&tar.Header{Name: name, Typeflag: workspacesync.TypeDelete}); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if count, err := workspacesync.CopyArchive(&sanitized, &input); err != nil || count != 2 {
		t.Fatalf("sanitize deletion-only archive: count %d, error %v", count, err)
	}
	for range 2 {
		command := exec.CommandContext(t.Context(), "/bin/sh", "-eu", "-c", unpackWorkspace, "heph-sync", workspace, workspace)
		command.Stdin = bytes.NewReader(sanitized.Bytes())
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("apply deletion: %v: %s", err, output)
		}
	}
	if _, err := os.Stat(filepath.Join(workspace, "delete me\n")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("deleted file still present: %v", err)
	}
	if _, err := os.Stat(filepath.Join(workspace, "keep")); err != nil {
		t.Fatal(err)
	}
}

func TestWorkspaceUnpackRejectsExistingSymlink(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	workspace := filepath.Join(base, "workspace")
	if err := os.Mkdir(workspace, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(base, filepath.Join(workspace, "link")); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct{ name, dir, file string }{
		{"entry parent", workspace, "link/escaped"},
		{"destination parent", filepath.Join(workspace, "link"), "escaped"},
	} {
		t.Run(test.name, func(t *testing.T) {
			var archive bytes.Buffer
			writer := tar.NewWriter(&archive)
			if err := writer.WriteHeader(&tar.Header{Name: test.file, Mode: 0644, Size: 1}); err != nil {
				t.Fatal(err)
			}
			if _, err := writer.Write([]byte("x")); err != nil {
				t.Fatal(err)
			}
			if err := writer.Close(); err != nil {
				t.Fatal(err)
			}
			command := exec.CommandContext(t.Context(), "/bin/sh", "-eu", "-c", unpackWorkspace, "heph-sync", workspace, test.dir)
			var sanitized bytes.Buffer
			if _, err := workspacesync.CopyArchive(&sanitized, &archive); err != nil {
				t.Fatal(err)
			}
			command.Stdin = &sanitized
			if output, err := command.CombinedOutput(); err == nil || len(output) != 0 {
				t.Fatalf("expected symlink guard to reject archive, output %q, error %v", output, err)
			}
			if _, err := os.Stat(filepath.Join(base, "escaped")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("unpack touched file outside the workspace: %v", err)
			}
		})
	}
}
