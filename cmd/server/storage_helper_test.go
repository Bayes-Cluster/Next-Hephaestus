package main

import (
	"archive/zip"
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/storage"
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

// The metric scan helper carries the per-file allowance and reports whether files were
// read to the end, with two TensorBoard Event records for loss at steps 7 and 8.
func TestStorageHelperScanJobMetrics(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "run"), 0700); err != nil {
		t.Fatal(err)
	}
	events, err := hex.DecodeString("11000000000000009d6db52e10072a0d0a0b0a046c6f7373150000003f704ded7c" +
		"11000000000000009d6db52e10082a0d0a0b0a046c6f7373150000000023f2c099")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "run", "events.out.tfevents.fixture"), events, 0600); err != nil {
		t.Fatal(err)
	}
	read := func(args []string) (storage.MetricBatch, error) {
		pipe, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		stdout := os.Stdout
		os.Stdout = w
		helperErr := runStorageHelper(t.Context(), args)
		w.Close()
		os.Stdout = stdout
		var out storage.MetricBatch
		data, readErr := io.ReadAll(pipe)
		if helperErr != nil {
			return out, helperErr
		}
		if readErr != nil {
			t.Fatal(readErr)
		}
		return out, json.Unmarshal(data, &out)
	}
	cursors := base64.RawStdEncoding.EncodeToString([]byte("null"))
	first, err := read([]string{"scan-job-metrics", dir, "run", "256", cursors})
	if err != nil || len(first.Points) != 2 || first.More {
		t.Fatalf("first scan = %+v, %v", first, err)
	}
	next, err := json.Marshal(first.Cursors)
	if err != nil {
		t.Fatal(err)
	}
	second, err := read([]string{"scan-job-metrics", dir, "run", "16", base64.RawStdEncoding.EncodeToString(next)})
	if err != nil || len(second.Points) != 0 || second.More {
		t.Fatalf("second scan = %+v, %v", second, err)
	}
	if _, err := read([]string{"scan-job-metrics", dir, "run", "0", cursors}); err == nil || err.Error() != "invalid storage helper arguments" {
		t.Fatalf("allowance check = %v", err)
	}
	if _, err := read([]string{"scan-job-metrics", dir, "run"}); err == nil || err.Error() != "invalid storage helper arguments" {
		t.Fatalf("argument check = %v", err)
	}
}
