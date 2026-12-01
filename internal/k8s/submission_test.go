package k8s

import (
	"context"
	"errors"
	"testing"
)

func TestRollbackSubmission(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	submissionErr := errors.New("input creation failed")
	deleteErr := errors.New("delete failed")
	err := rollbackSubmission(ctx, submissionErr, func(cleanup context.Context) error {
		if _, ok := cleanup.Deadline(); !ok || cleanup.Err() != nil {
			t.Fatal("expected a live, bounded cleanup context")
		}
		return deleteErr
	})
	if !errors.Is(err, submissionErr) || !errors.Is(err, deleteErr) {
		t.Fatalf("expected both errors, got %v", err)
	}
}
