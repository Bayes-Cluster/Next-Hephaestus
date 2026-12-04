package storage

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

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
		if err != nil || len(batch.Points) != count || batch.Cursors[name].Offset != int64(offset) {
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
