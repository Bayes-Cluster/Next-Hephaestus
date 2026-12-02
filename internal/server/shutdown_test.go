package server

import (
	"context"
	"net/http/httptest"
	"testing"
	"time"
)

func TestStreamShutdownPreservesRequestContext(t *testing.T) {
	shutdown, stop := context.WithCancel(context.Background())
	defer stop()
	s := server{streamShutdown: shutdown}
	r := httptest.NewRequest("GET", "/", nil)
	stream, release := s.streamRequest(r)
	defer release()

	stop()
	select {
	case <-stream.Context().Done():
	case <-time.After(time.Second):
		t.Fatal("stream survived shutdown")
	}
	if err := r.Context().Err(); err != nil {
		t.Fatalf("ordinary request canceled: %v", err)
	}
}
