package proxy

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	core "k8s.io/api/core/v1"
)

type blockedLogs struct {
	started chan struct{}
	closed  chan struct{}
	once    sync.Once
}

func (b *blockedLogs) Open(context.Context, string, string, core.PodLogOptions) (io.ReadCloser, error) {
	return b, nil
}

func (b *blockedLogs) Read([]byte) (int, error) {
	close(b.started)
	<-b.closed
	return 0, io.EOF
}

func (b *blockedLogs) Close() error {
	b.once.Do(func() { close(b.closed) })
	return nil
}

func TestFollowClosesUpstreamOnCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	logs := &blockedLogs{started: make(chan struct{}), closed: make(chan struct{})}
	defer logs.Close()
	req := httptest.NewRequest(http.MethodGet, "/", nil).WithContext(ctx)
	done := make(chan error, 1)
	go func() { done <- Write(httptest.NewRecorder(), req, logs, "u-alice", []string{"pod"}, true, 200) }()
	select {
	case <-logs.started:
	case <-time.After(time.Second):
		t.Fatal("log stream did not open")
	}
	cancel()
	select {
	case <-logs.closed:
	case <-time.After(time.Second):
		t.Fatal("upstream stream stayed open after cancellation")
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
