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
			if err := db.SaveJobMetrics(ctx, "uid", 0, batch); err != nil {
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
	cursor, rev, err := db.JobMetricCursors(ctx, "uid")
	if err != nil || rev != 1 || cursor["events"].Offset != 34 {
		t.Fatalf("checkpoint = %v, revision = %d, err = %v", cursor, rev, err)
	}
	batch.Points = []storage.TFScalar{{Tag: "loss", Step: 7, Value: 1, WallTime: 2}}
	if err := db.SaveJobMetrics(ctx, "uid", rev, batch); err != nil {
		t.Fatal(err)
	}
	points, err := db.JobMetrics(ctx, "uid", nil, 2)
	if err != nil || len(points) != 1 || points[0].Value != 1 {
		t.Fatalf("points = %v, err = %v", points, err)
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
	if err := db.SaveJobMetrics(t.Context(), "uid", 0, batch); err != nil {
		t.Fatal(err)
	}
	points, err := db.JobMetrics(t.Context(), "uid", nil, jobMetricLimit+1)
	if err != nil || len(points) != jobMetricLimit {
		t.Fatalf("points = %d, err = %v", len(points), err)
	}
}
