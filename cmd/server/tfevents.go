package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strconv"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/storage"
)

// readTFEvents writes NDJSON scalar rows followed by a checkpoint on success.
func readTFEvents(ctx context.Context, path, start string, out io.Writer) error {
	offset, err := strconv.ParseInt(start, 10, 64)
	if err != nil {
		return fmt.Errorf("invalid TFRecord offset: %w", err)
	}
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("TFRecord path %q must be a regular file", path)
	}
	encoder := json.NewEncoder(out)
	next, err := storage.ReadTFEvents(ctx, file, offset, func(s storage.TFScalar) error {
		return encoder.Encode(s)
	})
	if err != nil {
		return err
	}
	return encoder.Encode(struct {
		NextOffset int64 `json:"next_offset"`
	}{NextOffset: next})
}
