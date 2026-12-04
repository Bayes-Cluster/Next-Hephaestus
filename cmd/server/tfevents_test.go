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

func TestReadTFEventsImplicitFloatZero(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.out.tfevents.zero")
	// Event at step 7 with a rank-0 DT_FLOAT tensor and no float_val.
	frame := []byte{
		18, 0, 0, 0, 0, 0, 0, 0, 36, 31, 100, 37,
		16, 7, 42, 14, 10, 12, 10, 4, 108, 111, 115, 115, 66, 4, 8, 1, 18, 0,
		99, 61, 83, 126,
	}
	if err := os.WriteFile(path, frame, 0600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := readTFEvents(context.Background(), path, "0", &out); err != nil {
		t.Fatal(err)
	}
	want := "{\"tag\":\"loss\",\"step\":7,\"wall_time\":0,\"value\":0}\n{\"next_offset\":34}\n"
	if out.String() != want {
		t.Fatalf("output = %q, want %q", out.String(), want)
	}
}
