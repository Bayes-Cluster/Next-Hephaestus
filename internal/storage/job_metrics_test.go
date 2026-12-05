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
		batch, err = ScanJobMetrics(t.Context(), root, ".", batch.Cursors, 16)
		if err != nil {
			t.Fatal(err)
		}
		total += len(batch.Points)
	}
	if total != 34 {
		t.Fatalf("collected %d scalars, want 34", total)
	}
	// Once the rotation has read every file out, the scans report the job complete.
	if batch.More {
		t.Fatal("a fully rotated directory must report no more")
	}
}

// Sixty-five single-point files rotate over two scans; a scan reports no more only once
// a full rotation has found nothing left to read in any of them.
func TestScanJobMetricsFileRotationConverges(t *testing.T) {
	root := t.TempDir()
	summary := eventField(1, append(eventField(1, []byte("loss")), 21, 0, 0, 128, 63))
	frame := recordFixture(eventField(5, summary))
	for i := range 65 {
		name := fmt.Sprintf("events.out.tfevents.%02d", i)
		if err := os.WriteFile(filepath.Join(root, name), frame, 0600); err != nil {
			t.Fatal(err)
		}
	}
	var batch MetricBatch
	total := 0
	for range 5 {
		var err error
		batch, err = ScanJobMetrics(t.Context(), root, ".", batch.Cursors, 16)
		if err != nil {
			t.Fatal(err)
		}
		total += len(batch.Points)
		if !batch.More {
			break
		}
	}
	if batch.More {
		t.Fatalf("65 one-point files never reach complete, collected %d", total)
	}
	if total != 65 {
		t.Fatalf("collected %d points, want 65", total)
	}
}

// A file the scanner cannot open keeps the collection incomplete — and stuck, since the
// scan can make no progress — until access is restored and a later scan finishes it.
func TestScanJobMetricsUnopenableFile(t *testing.T) {
	root := t.TempDir()
	locked := filepath.Join(root, "events.out.tfevents.locked")
	if err := os.WriteFile(locked, recordFixture(eventFixture()), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(locked, 0000); err != nil {
		t.Fatal(err)
	}
	first, err := ScanJobMetrics(t.Context(), root, ".", nil, 16)
	if err != nil || !first.More || !first.Stalled {
		t.Fatalf("an unopenable file must stay pending and stalled: %+v, %v", first, err)
	}
	if err := os.Chmod(locked, 0600); err != nil {
		t.Fatal(err)
	}
	second, err := ScanJobMetrics(t.Context(), root, ".", first.Cursors, 16)
	if err != nil || len(second.Points) != 2 || second.More || second.Stalled {
		t.Fatalf("unlocked scan = %+v, %v", second, err)
	}
}

// A file whose last record is truncated holds bytes the parser cannot collect: once the
// readable records are in, the scan is stuck, not merely pending.
func TestScanJobMetricsTruncatedTailRecord(t *testing.T) {
	root := t.TempDir()
	record := recordFixture(eventFixture())
	data := append(bytes.Clone(record), record[:20]...)
	if err := os.WriteFile(filepath.Join(root, "events.out.tfevents.fixture"), data, 0600); err != nil {
		t.Fatal(err)
	}
	first, err := ScanJobMetrics(t.Context(), root, ".", nil, 16)
	if err != nil || len(first.Points) != 2 || !first.More || first.Stalled {
		t.Fatalf("first scan of a truncated tail = %+v, %v", first, err)
	}
	second, err := ScanJobMetrics(t.Context(), root, ".", first.Cursors, 16)
	if err != nil || !second.More || !second.Stalled {
		t.Fatalf("a truncated record must stall the next scan = %+v, %v", second, err)
	}
}

// A saved cursor past a replaced file's size is invalid: the file will be re-read from
// scratch, so the scan reports unread data until the rotation comes back to it.
func TestScanJobMetricsReplacedFileKeepsPending(t *testing.T) {
	root := t.TempDir()
	summary := eventField(1, append(eventField(1, []byte("loss")), 21, 0, 0, 128, 63))
	frame := recordFixture(eventField(5, summary))
	short := recordFixture(eventField(5, eventField(1, append(eventField(1, []byte("a")), 21, 0, 0, 128, 63))))
	for i := range 65 {
		name := fmt.Sprintf("events.out.tfevents.%02d", i)
		if err := os.WriteFile(filepath.Join(root, name), frame, 0600); err != nil {
			t.Fatal(err)
		}
	}
	var batch MetricBatch
	total := 0
	for range 4 {
		var err error
		batch, err = ScanJobMetrics(t.Context(), root, ".", batch.Cursors, 16)
		if err != nil {
			t.Fatal(err)
		}
		total += len(batch.Points)
		if !batch.More {
			break
		}
	}
	if batch.More || total != 65 {
		t.Fatalf("baseline run = %d points, more = %v", total, batch.More)
	}
	if err := os.WriteFile(filepath.Join(root, "events.out.tfevents.62"), short, 0600); err != nil {
		t.Fatal(err)
	}
	// This rotation visits the other 64 files; the invalid cursor keeps the run pending.
	third, err := ScanJobMetrics(t.Context(), root, ".", batch.Cursors, 16)
	if err != nil || !third.More {
		t.Fatalf("a replaced file must keep the run pending: %+v, %v", third, err)
	}
	fourth, err := ScanJobMetrics(t.Context(), root, ".", third.Cursors, 16)
	if err != nil || fourth.More || len(fourth.Points) != 1 {
		t.Fatalf("replaced file never completes: %+v, %v", fourth, err)
	}
}

// An events file under ten nested directories is beyond the walk depth; a terminal scan
// fails loudly instead of missing it, while a run that ends within the limit scans normally.
func TestScanJobMetricsDepthLimit(t *testing.T) {
	t.Run("beyond the depth limit fails", func(t *testing.T) {
		root := t.TempDir()
		deep := filepath.Join(root, "d1", "d2", "d3", "d4", "d5", "d6", "d7", "d8", "d9", "d10")
		if err := os.MkdirAll(deep, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(deep, "events.out.tfevents.deep"), recordFixture(eventFixture()), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := ScanJobMetrics(t.Context(), root, ".", nil, 256); err == nil {
			t.Fatal("an events file beyond the walk depth must fail the scan")
		}
	})
	t.Run("within the depth limit scans", func(t *testing.T) {
		root := t.TempDir()
		shallow := filepath.Join(root, "e1", "e2", "e3", "e4", "e5", "e6", "e7", "e8")
		if err := os.MkdirAll(shallow, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(shallow, "events.out.tfevents.shallow"), recordFixture(eventFixture()), 0600); err != nil {
			t.Fatal(err)
		}
		batch, err := ScanJobMetrics(t.Context(), root, ".", nil, 16)
		if err != nil || len(batch.Points) != 2 {
			t.Fatalf("a run ending at the depth limit = %+v, %v", batch, err)
		}
	})
}

// A malformed record fails the scan even with valid records around it.
func TestScanJobMetricsMalformedRecord(t *testing.T) {
	root := t.TempDir()
	good := recordFixture(eventFixture())
	bad := bytes.Clone(good)
	bad[len(bad)-1] ^= 0xff // corrupt the payload CRC
	data := append(bytes.Clone(good), bad...)
	data = append(data, good...)
	if err := os.WriteFile(filepath.Join(root, "events.out.tfevents.fixture"), data, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := ScanJobMetrics(t.Context(), root, ".", nil, 16); err == nil {
		t.Fatal("a malformed record must fail the scan")
	}
}

// A subdirectory whose contents are out of reach keeps a terminal scan from reporting
// complete over events files it never listed, while a live scan keeps collecting what it
// can from the files it can read.
func TestScanJobMetricsUnopenableSubdir(t *testing.T) {
	layout := func(t *testing.T, mode os.FileMode) string {
		t.Helper()
		root := t.TempDir()
		if err := os.WriteFile(filepath.Join(root, "events.out.tfevents.top"), recordFixture(eventFixture()), 0600); err != nil {
			t.Fatal(err)
		}
		sub := filepath.Join(root, "sub")
		if err := os.Mkdir(sub, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(sub, "events.out.tfevents.hidden"), recordFixture(eventFixture()), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(sub, mode); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(sub, 0700) })
		return root
	}
	t.Run("subdirectory that cannot be opened", func(t *testing.T) {
		root := layout(t, 0000)
		if _, err := ScanJobMetrics(t.Context(), root, ".", nil, 256); err == nil {
			t.Fatal("an unopenable subdirectory must fail a terminal scan")
		}
		live, err := ScanJobMetrics(t.Context(), root, ".", nil, 16)
		if err != nil || len(live.Points) != 2 {
			t.Fatalf("a live scan must collect what it can: %+v, %v", live, err)
		}
	})
	t.Run("subdirectory that can be listed but not searched", func(t *testing.T) {
		root := layout(t, 0644)
		if _, err := ScanJobMetrics(t.Context(), root, ".", nil, 256); err == nil {
			t.Fatal("an unsearchable subdirectory must fail a terminal scan")
		}
		live, err := ScanJobMetrics(t.Context(), root, ".", nil, 16)
		if err != nil || len(live.Points) != 2 {
			t.Fatalf("a live scan must collect what it can: %+v, %v", live, err)
		}
	})
}

// A directory beyond the walk depth fails a terminal scan, so the status cannot lie; a
// live scan keeps collecting what it can from the files within the limit.
func TestScanJobMetricsDepthLimitByPhase(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "events.out.tfevents.top"), recordFixture(eventFixture()), 0600); err != nil {
		t.Fatal(err)
	}
	deep := filepath.Join(root, "d1", "d2", "d3", "d4", "d5", "d6", "d7", "d8", "d9")
	if err := os.MkdirAll(deep, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(deep, "events.out.tfevents.deep"), recordFixture(eventFixture()), 0600); err != nil {
		t.Fatal(err)
	}
	live, err := ScanJobMetrics(t.Context(), root, ".", nil, 16)
	if err != nil || len(live.Points) != 2 {
		t.Fatalf("a live scan must collect what it can: %+v, %v", live, err)
	}
	if _, err := ScanJobMetrics(t.Context(), root, ".", nil, 256); err == nil {
		t.Fatal("a terminal scan must fail on a directory beyond the walk depth")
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
	first, err := ScanJobMetrics(t.Context(), root, ".", nil, 16)
	if err != nil || len(first.Points) != 0 || first.Cursors[key].Offset != int64(len(prefix)) || !first.More {
		t.Fatalf("first scan: %+v, %v", first, err)
	}
	partial, err := ScanJobMetrics(t.Context(), root, ".", first.Cursors, 16)
	if err != nil || len(partial.Points) != 16 || partial.Cursors[key].Offset != int64(len(prefix)) || !partial.More {
		t.Fatalf("partial scan: %+v, %v", partial, err)
	}
	resumed, err := ScanJobMetrics(t.Context(), root, ".", partial.Cursors, 16)
	if err != nil || len(resumed.Points) != 1 || resumed.Points[0].Tag != "16" || resumed.More {
		t.Fatalf("resumed scan: %+v, %v", resumed, err)
	}
	if err := os.WriteFile(file, append(bytes.Clone(prefix), recordFixture(eventFixture())...), 0600); err != nil {
		t.Fatal(err)
	}
	replaced, err := ScanJobMetrics(t.Context(), root, ".", partial.Cursors, 16)
	if err != nil || len(replaced.Points) != 2 || replaced.Points[0].Tag != "loss" || replaced.More {
		t.Fatalf("replacement scan: %+v, %v", replaced, err)
	}
}

// A terminal scan fills the batch from one file, and a file with more than 256 points
// converges over two scans through the in-frame cursor.
func TestScanJobMetricsTerminalConvergence(t *testing.T) {
	root := t.TempDir()
	name := "events.out.tfevents.fixture"
	var summary []byte
	for i := range 300 {
		summary = append(summary, eventField(1, append(eventField(1, []byte(fmt.Sprint(i))), 21, 0, 0, 128, 63))...)
	}
	if err := os.WriteFile(filepath.Join(root, name), recordFixture(eventField(5, summary)), 0600); err != nil {
		t.Fatal(err)
	}
	first, err := ScanJobMetrics(t.Context(), root, ".", nil, 256)
	if err != nil || len(first.Points) != 256 || !first.More {
		t.Fatalf("first terminal scan: %+v, %v", first, err)
	}
	second, err := ScanJobMetrics(t.Context(), root, ".", first.Cursors, 256)
	if err != nil || len(second.Points) != 44 || second.More {
		t.Fatalf("second terminal scan: %+v, %v", second, err)
	}
}

func TestScanJobMetricsRotationAndMissing(t *testing.T) {
	root := t.TempDir()
	run := filepath.Join(root, "run")
	batch, err := ScanJobMetrics(t.Context(), root, "run", nil, 16)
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
		batch, err = ScanJobMetrics(t.Context(), root, "run", batch.Cursors, 16)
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
