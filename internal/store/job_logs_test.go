package store

import (
	"bytes"
	"testing"
)

func TestJobLogSnapshots(t *testing.T) {
	ctx := t.Context()
	db, err := Open(ctx, "sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	input := append([]byte("discard"), bytes.Repeat([]byte("x"), 256<<10)...)
	for _, data := range [][]byte{input, []byte("retry")} {
		if err := db.RecordJobLog(ctx, "job", "pod-uid", "pod", "main", false, "OOMKilled", data); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := db.JobLogs(ctx, "job", "pod")
	if err != nil || len(rows) != 1 || !rows[0].Truncated || !bytes.Equal(rows[0].Data, input[7:]) || rows[0].Reason != "OOMKilled" {
		t.Fatalf("unexpected snapshot count %d (error %v)", len(rows), err)
	}
	rows, err = db.JobLogs(ctx, "another-job", "pod")
	if err != nil || len(rows) != 0 {
		t.Fatalf("cross-UID snapshot count %d (error %v)", len(rows), err)
	}
}
