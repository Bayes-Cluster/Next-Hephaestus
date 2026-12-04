package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestReadTFEventsCheckpoint(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.out.tfevents.fixture")
	// One empty TFRecord, followed by two bytes of an unfinished header.
	frame := []byte{0, 0, 0, 0, 0, 0, 0, 0, 0x29, 0x03, 0x98, 0x07, 0xd8, 0xea, 0x82, 0xa2, 0, 0}
	if err := os.WriteFile(path, frame, 0600); err != nil {
		t.Fatal(err)
	}
	for _, start := range []string{"0", "16"} {
		var out bytes.Buffer
		if err := readTFEvents(context.Background(), path, start, &out); err != nil {
			t.Fatal(err)
		}
		if out.String() != "{\"next_offset\":16}\n" {
			t.Fatalf("start=%s output=%q", start, out.String())
		}
	}
}
