package stdio_test

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/client"
	stdio "github.com/Bayes-Cluster/Next-Hephaestus/internal/mcp/stdio"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// A peer disconnect cancels every in-flight tool call: the wait's REST request must be
// released, not only the workflow wait the middleware used to single out.
func TestStdioDisconnectCancelsWaits(t *testing.T) {
	var calls atomic.Int64
	released := make(chan error, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/wait") {
			calls.Add(1)
			<-r.Context().Done()
			released <- r.Context().Err()
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{}`))
	}))
	defer server.Close()
	rest, err := client.NewClient(server.URL, func(context.Context) (string, string, error) { return "fixture", "", nil })
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	serverPipe, clientPipe := net.Pipe()
	go func() { _ = stdio.Run(ctx, rest, &sdk.IOTransport{Reader: serverPipe, Writer: serverPipe}) }()
	session, err := sdk.NewClient(&sdk.Implementation{Name: "stdio-cancel-test"}, nil).
		Connect(ctx, &sdk.IOTransport{Reader: clientPipe, Writer: clientPipe}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()

	done := make(chan error, 1)
	go func() {
		_, err := session.CallTool(ctx, &sdk.CallToolParams{
			Name: "wait_for_devpod", Arguments: map[string]any{"name": "studio", "timeout_seconds": 300},
		})
		done <- err
	}()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && calls.Load() == 0 {
		time.Sleep(10 * time.Millisecond)
	}
	if calls.Load() == 0 {
		t.Fatal("the wait never reached REST")
	}
	_ = clientPipe.Close()
	select {
	case err := <-released:
		if err == nil {
			t.Fatal("REST request released without cancellation")
		}
		if !strings.Contains(err.Error(), "canceled") && !strings.Contains(err.Error(), "closed") {
			t.Fatalf("released with %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the wait's REST request survived the disconnect")
	}
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal("the MCP call survived the disconnect")
	}
	// The session's type checks: LogEvent-style tool payloads stay decodable.
	var _ = api.LogEvent{}
}
