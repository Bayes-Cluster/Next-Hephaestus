package server

import (
	"archive/tar"
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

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
			command.Stdin = &archive
			if output, err := command.CombinedOutput(); err == nil || len(output) != 0 {
				t.Fatalf("expected symlink guard to reject archive, output %q, error %v", output, err)
			}
			if _, err := os.Stat(filepath.Join(base, "escaped")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("unpack touched file outside the workspace: %v", err)
			}
		})
	}
}
