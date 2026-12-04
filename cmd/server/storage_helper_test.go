package main

import (
	"archive/zip"
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStorageHelperUnpack(t *testing.T) {
	var archive bytes.Buffer
	writer := zip.NewWriter(&archive)
	out, err := writer.Create("model/weights.bin")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := out.Write([]byte("weights")); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	upload := filepath.Join(dir, "upload.zip")
	if err := os.WriteFile(upload, archive.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(dir, "models", "m", "v1")
	if err := runStorageHelper(t.Context(), []string{"unpack", upload, target}); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(filepath.Join(target, "model", "weights.bin")); err != nil || string(data) != "weights" {
		t.Fatalf("unpacked file = %q, %v", data, err)
	}
	if err := os.WriteFile(upload, []byte("PK\x03\x04 broken"), 0600); err != nil {
		t.Fatal(err)
	}
	next := filepath.Join(dir, "models", "m", "v2")
	err = runStorageHelper(t.Context(), []string{"unpack", upload, next})
	if err == nil || !strings.Contains(err.Error(), "not a valid zip file") {
		t.Fatalf("broken archive = %v", err)
	}
	if _, err := os.Lstat(next); !os.IsNotExist(err) {
		t.Fatalf("published a broken archive: %v", err)
	}
	if err := runStorageHelper(t.Context(), []string{"unpack", upload}); err == nil || err.Error() != "invalid storage helper arguments" {
		t.Fatalf("argument check = %v", err)
	}
}
