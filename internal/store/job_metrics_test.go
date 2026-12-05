package store

import (
	"path/filepath"
	"sync"
	"testing"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/storage"
)

func TestJobMetricsConcurrentReplayAndReopen(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "metrics.db")
	db, err := Open(ctx, "sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	batch := storage.MetricBatch{
		Cursors: map[string]storage.MetricCursor{"events": {Offset: 34}},
		Points:  []storage.TFScalar{{Tag: "loss", Step: 7, Value: 2, WallTime: 1}},
	}
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := db.SaveJobMetrics(ctx, "uid", 0, batch, MetricComplete); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	db.Close()
	db, err = Open(ctx, "sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	cursor, rev, _, err := db.JobMetricCursors(ctx, "uid")
	if err != nil || rev != 1 || cursor["events"].Offset != 34 {
		t.Fatalf("checkpoint = %v, revision = %d, err = %v", cursor, rev, err)
	}
	batch.Points = []storage.TFScalar{{Tag: "loss", Step: 7, Value: 1, WallTime: 2}}
	if _, err := db.SaveJobMetrics(ctx, "uid", rev, batch, MetricComplete); err != nil {
		t.Fatal(err)
	}
	points, err := db.JobMetrics(ctx, "uid", nil, 2)
	if err != nil || len(points) != 1 || points[0].Value != 1 {
		t.Fatalf("points = %v, err = %v", points, err)
	}
}

// The collection status round-trips with the cursors, survives a failed scan between two
// successful ones, and reopens from the database.
func TestJobMetricsStatusRoundTrip(t *testing.T) {
	ctx := t.Context()
	db, driver, dsn := groupDatabase(t)
	batch := storage.MetricBatch{
		Cursors: map[string]storage.MetricCursor{"events": {Offset: 12}},
		Points:  []storage.TFScalar{{Tag: "loss", Step: 7, Value: 2, WallTime: 1}},
		More:    true,
	}
	if _, err := db.SaveJobMetrics(ctx, "uid", 0, batch, MetricPending); err != nil {
		t.Fatal(err)
	}
	cursors, revision, status, err := db.JobMetricCursors(ctx, "uid")
	if err != nil || revision != 1 || status != MetricPending || cursors["events"].Offset != 12 {
		t.Fatalf("cursors = %v, revision = %d, status = %q, err = %v", cursors, revision, status, err)
	}
	if _, err := db.SaveJobMetricStatus(ctx, "uid", revision, MetricFailed); err != nil {
		t.Fatal(err)
	}
	cursors, revision, status, err = db.JobMetricCursors(ctx, "uid")
	if err != nil || revision != 2 || status != MetricFailed || cursors["events"].Offset != 12 {
		t.Fatalf("cursors = %v, revision = %d, status = %q, err = %v", cursors, revision, status, err)
	}
	batch.More = false
	if _, err := db.SaveJobMetrics(ctx, "uid", revision, batch, MetricComplete); err != nil {
		t.Fatal(err)
	}
	if _, revision, status, err = db.JobMetricCursors(ctx, "uid"); err != nil || revision != 3 || status != MetricComplete {
		t.Fatalf("revision = %d, status = %q, err = %v", revision, status, err)
	}
	db.Close()
	db, err = Open(ctx, driver, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, _, status, err = db.JobMetricCursors(ctx, "uid"); err != nil || status != MetricComplete {
		t.Fatalf("reopened status = %q, err = %v", status, err)
	}
}

// A save against a revision another writer already replaced reports the loss and
// writes nothing.
func TestJobMetricsSaveConflict(t *testing.T) {
	ctx := t.Context()
	db, _, _ := groupDatabase(t)
	batch := func(offset int64, more bool) storage.MetricBatch {
		return storage.MetricBatch{Cursors: map[string]storage.MetricCursor{"k": {Offset: offset}}, More: more}
	}
	won, err := db.SaveJobMetrics(ctx, "uid", 0, batch(1, true), MetricPending)
	if err != nil || !won {
		t.Fatalf("first save won = %v, err = %v", won, err)
	}
	if won, err = db.SaveJobMetrics(ctx, "uid", 0, batch(2, false), MetricComplete); err != nil || won {
		t.Fatalf("stale save won = %v, err = %v", won, err)
	}
	cursors, revision, status, err := db.JobMetricCursors(ctx, "uid")
	if err != nil || revision != 1 || status != MetricPending || cursors["k"].Offset != 1 {
		t.Fatalf("winner overwritten: cursors = %v, revision = %d, status = %q, err = %v", cursors, revision, status, err)
	}
	if won, err = db.SaveJobMetricStatus(ctx, "uid", revision, MetricFailed); err != nil || !won {
		t.Fatalf("status save won = %v, err = %v", won, err)
	}
	if won, err = db.SaveJobMetricStatus(ctx, "uid", revision, MetricFailed); err != nil || won {
		t.Fatalf("stale status save won = %v, err = %v", won, err)
	}
}

func TestJobMetricsLimit(t *testing.T) {
	db, err := Open(t.Context(), "sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	batch := storage.MetricBatch{}
	for step := range jobMetricLimit + 20 {
		batch.Points = append(batch.Points, storage.TFScalar{Tag: "loss", Step: int64(step)})
	}
	if _, err := db.SaveJobMetrics(t.Context(), "uid", 0, batch, MetricComplete); err != nil {
		t.Fatal(err)
	}
	points, err := db.JobMetrics(t.Context(), "uid", nil, jobMetricLimit+1)
	if err != nil || len(points) != jobMetricLimit {
		t.Fatalf("points = %d, err = %v", len(points), err)
	}
}
