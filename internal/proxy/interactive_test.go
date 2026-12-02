package proxy

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	"github.com/gorilla/websocket"
	"k8s.io/client-go/tools/remotecommand"
)

func TestTerminalHeartbeat(t *testing.T) {
	exited := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		serveTerminal(w, r, func(ctx context.Context, _ remotecommand.StreamOptions) error {
			<-ctx.Done()
			close(exited)
			return ctx.Err()
		}, func() {}, 10*time.Millisecond, 250*time.Millisecond, nil)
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
	respondUntil := time.Now().Add(500 * time.Millisecond)
	pong := client.PingHandler()
	client.SetPingHandler(func(data string) error {
		if time.Now().Before(respondUntil) {
			return pong(data)
		}
		return nil
	})
	if err := client.SetReadDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := client.ReadMessage(); err == nil {
		t.Fatal("expected disconnected peer")
	}
	if time.Now().Before(respondUntil) {
		t.Fatal("terminal disconnected while responding to pings")
	}
	select {
	case <-exited:
	case <-time.After(2 * time.Second):
		t.Fatal("missing pong did not cancel exec")
	}
}

func TestTerminalInputOverflow(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ServeTerminal(w, r, func(ctx context.Context, _ remotecommand.StreamOptions) error {
			<-ctx.Done()
			return ctx.Err()
		}, func() {})
	}))
	defer server.Close()
	client, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	if err := client.SetReadDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	msg := api.TerminalMessage{Type: "stdin", Data: make([]byte, 64<<10)}
	for range 18 {
		if err := client.WriteJSON(msg); err != nil {
			t.Fatal(err)
		}
	}
	_, _, err = client.ReadMessage()
	var closeErr *websocket.CloseError
	if !errors.As(err, &closeErr) || closeErr.Code != websocket.CloseTryAgainLater || closeErr.Text != "terminal input buffer full" {
		t.Fatalf("expected input overflow close, got %v", err)
	}
}

func TestTerminalBuffersInputBurst(t *testing.T) {
	const want = "abcdefghijkl"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ServeTerminal(w, r, func(ctx context.Context, opts remotecommand.StreamOptions) error {
			if opts.TerminalSizeQueue.Next() == nil {
				return ctx.Err()
			}
			buf := make([]byte, len(want))
			if _, err := io.ReadFull(opts.Stdin, buf); err != nil {
				return err
			}
			_, err := opts.Stdout.Write(buf)
			return err
		}, func() {})
	}))
	defer server.Close()
	client, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	if err := client.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	for i := range len(want) {
		if err := client.WriteJSON(api.TerminalMessage{Type: "stdin", Data: []byte(want[i : i+1])}); err != nil {
			t.Fatal(err)
		}
	}
	if err := client.WriteJSON(api.TerminalMessage{Type: "resize", Width: 80, Height: 24}); err != nil {
		t.Fatal(err)
	}
	var msg api.TerminalMessage
	if err := client.ReadJSON(&msg); err != nil {
		t.Fatal(err)
	}
	if msg.Type != "stdout" || string(msg.Data) != want {
		t.Fatalf("got %+v, want stdout %q", msg, want)
	}
}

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
