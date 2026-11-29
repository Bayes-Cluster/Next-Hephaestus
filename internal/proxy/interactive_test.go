package proxy

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	"github.com/gorilla/websocket"
	"k8s.io/client-go/tools/remotecommand"
)

func TestTerminalDisconnectCancelsExecWithUnreadStdin(t *testing.T) {
	received := make(chan struct{}, 1)
	exited := make(chan struct{})
	release := make(chan struct{})
	defer close(release)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ServeTerminal(w, r, func(ctx context.Context, _ remotecommand.StreamOptions) error {
			select {
			case <-release:
			case <-ctx.Done():
			}
			close(exited)
			return ctx.Err()
		}, func() { received <- struct{}{} })
	}))
	defer server.Close()
	client, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	if err := client.WriteJSON(api.TerminalMessage{Type: "stdin", Data: []byte("pending")}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-received:
	case <-time.After(2 * time.Second):
		t.Fatal("terminal did not receive stdin")
	}
	client.Close()
	select {
	case <-exited:
	case <-time.After(2 * time.Second):
		t.Fatal("remote exec stayed open after the client disconnected")
	}
}
