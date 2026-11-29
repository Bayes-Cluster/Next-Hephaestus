package mcp

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"testing"
	"time"
)

func TestHandlerTransportStreamsFlushedResponse(t *testing.T) {
	writeBody := make(chan struct{})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	client := &http.Client{Transport: handlerTransport{handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		if err := http.NewResponseController(w).Flush(); err != nil {
			http.Error(w, "streaming unavailable", http.StatusInternalServerError)
			return
		}
		select {
		case <-r.Context().Done():
			return
		case <-writeBody:
			fmt.Fprint(w, "data: workload started\n\n")
		}
	})}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://hephaestus.internal/api/v1/jobs/worker/logs", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("response = %s, headers = %v", resp.Status, resp.Header)
	}
	close(writeBody)
	body, err := io.ReadAll(resp.Body)
	if err != nil || string(body) != "data: workload started\n\n" {
		t.Fatalf("response body = %q, %v", body, err)
	}
}
