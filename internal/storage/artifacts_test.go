package storage

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestCopyArtifactKeepsExistingTarget(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "source", "v1")
	target := filepath.Join(root, "private", "models", "weights", "v1")
	write := func(content string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Join(source, "nested"), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(source, "nested", "weights.bin"), []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
	}
	// A missing source fails instead of leaving an empty version behind.
	if _, err := CopyArtifact(root, "source/v1", target, ""); err == nil {
		t.Fatal("copied a source that does not exist")
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Fatalf("a failed transfer left a target behind: %v", err)
	}

	write("first")
	written, err := CopyArtifact(root, "source/v1", target, "")
	if err != nil || written != int64(len("first")) {
		t.Fatalf("copy = %d bytes, %v", written, err)
	}
	if copied, err := os.ReadFile(filepath.Join(target, "nested", "weights.bin")); err != nil || string(copied) != "first" {
		t.Fatalf("copied %q, %v", copied, err)
	}

	// A transfer repeated after its first run committed finds the copy and leaves it as it is.
	write("second")
	if _, err := CopyArtifact(root, "source/v1", target, ""); err != nil {
		t.Fatalf("transfer onto an existing target: %v", err)
	}
	if copied, err := os.ReadFile(filepath.Join(target, "nested", "weights.bin")); err != nil || string(copied) != "first" {
		t.Fatalf("existing target now holds %q, %v", copied, err)
	}
	if entries, err := os.ReadDir(filepath.Dir(target)); err != nil || !slices.Equal([]string{entries[0].Name()}, []string{"v1"}) {
		t.Fatalf("transfer left staging entries behind: %v, %v", entries, err)
	}
}
