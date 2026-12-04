package storage

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestScanJobMetricsResumesFrameAndFiles(t *testing.T) {
	root := t.TempDir()
	var summary []byte
	for i := range 17 {
		summary = append(summary, eventField(1, append(eventField(1, []byte(fmt.Sprint(i))), 21, 0, 0, 128, 63))...)
	}
	frame := recordFixture(eventField(5, summary))
	for i := range 65 {
		name := fmt.Sprintf("events.out.tfevents.%02d", i)
		data := []byte{}
		if i >= 63 {
			data = frame
		}
		if err := os.WriteFile(filepath.Join(root, name), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	var batch MetricBatch
	total := 0
	for range 5 {
		var err error
		batch, err = ScanJobMetrics(t.Context(), root, ".", batch.Cursors)
		if err != nil {
			t.Fatal(err)
		}
		total += len(batch.Points)
	}
	if total != 34 {
		t.Fatalf("collected %d scalars, want 34", total)
	}
}

func TestScanJobMetricsFrameBudgetAndTruncate(t *testing.T) {
	root := t.TempDir()
	name := "events.out.tfevents.fixture"
	file := filepath.Join(root, name)
	var summary []byte
	for i := range 17 {
		summary = append(summary, eventField(1, append(eventField(1, []byte(fmt.Sprint(i))), 21, 0, 0, 128, 63))...)
	}
	payload := append(eventField(5, summary), eventField(6, make([]byte, 256<<10))...)
	large := recordFixture(payload)
	prefix := recordFixture(nil)
	if err := os.WriteFile(file, append(bytes.Clone(prefix), large...), 0600); err != nil {
		t.Fatal(err)
	}
	key := metricFileKey(name)
	first, err := ScanJobMetrics(t.Context(), root, ".", nil)
	if err != nil || len(first.Points) != 0 || first.Cursors[key].Offset != int64(len(prefix)) {
		t.Fatalf("first scan: %+v, %v", first, err)
	}
	partial, err := ScanJobMetrics(t.Context(), root, ".", first.Cursors)
	if err != nil || len(partial.Points) != 16 || partial.Cursors[key].Offset != int64(len(prefix)) {
		t.Fatalf("partial scan: %+v, %v", partial, err)
	}
	resumed, err := ScanJobMetrics(t.Context(), root, ".", partial.Cursors)
	if err != nil || len(resumed.Points) != 1 || resumed.Points[0].Tag != "16" {
		t.Fatalf("resumed scan: %+v, %v", resumed, err)
	}
	if err := os.WriteFile(file, append(bytes.Clone(prefix), recordFixture(eventFixture())...), 0600); err != nil {
		t.Fatal(err)
	}
	replaced, err := ScanJobMetrics(t.Context(), root, ".", partial.Cursors)
	if err != nil || len(replaced.Points) != 2 || replaced.Points[0].Tag != "loss" {
		t.Fatalf("replacement scan: %+v, %v", replaced, err)
	}
}

func TestScanJobMetricsRotationAndMissing(t *testing.T) {
	root := t.TempDir()
	run := filepath.Join(root, "run")
	batch, err := ScanJobMetrics(t.Context(), root, "run", nil)
	if err != nil || len(batch.Points) != 0 {
		t.Fatalf("missing run returned %+v, %v", batch, err)
	}
	if err := os.Mkdir(run, 0700); err != nil {
		t.Fatal(err)
	}
	const name = "events.out.tfevents.current"
	record := recordFixture(eventFixture())
	write := func(name string, data []byte) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(run, name), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	scan := func(count, offset int) {
		t.Helper()
		batch, err = ScanJobMetrics(t.Context(), root, "run", batch.Cursors)
		if err != nil || len(batch.Points) != count || batch.Cursors[metricFileKey(name)].Offset != int64(offset) {
			t.Fatalf("scan = %+v, %v", batch, err)
		}
	}
	write(name, append(bytes.Clone(record), record[:9]...))
	scan(2, len(record))
	write(name, append(bytes.Clone(record), record...))
	scan(2, 2*len(record))
	scan(0, 2*len(record))
	if err := os.Rename(filepath.Join(run, name), filepath.Join(run, name+".old")); err != nil {
		t.Fatal(err)
	}
	write(name, record)
	scan(6, len(record))
	scan(0, len(record))
	if err := os.Remove(filepath.Join(run, name)); err != nil {
		t.Fatal(err)
	}
	scan(0, 0)
}
