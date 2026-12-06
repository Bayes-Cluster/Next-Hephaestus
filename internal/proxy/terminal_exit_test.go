package proxy

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	"github.com/gorilla/websocket"
	"k8s.io/client-go/tools/remotecommand"
	"k8s.io/client-go/util/exec"
)

// A non-zero remote exit rides its own exit_code field on the error frame, so the CLI can
// forward the real status; negative statuses (signals) do not ride along.
func TestTerminalExitCodeFrame(t *testing.T) {
	for _, tc := range []struct {
		name     string
		err      error
		wantCode *int
	}{
		{"exit 7", &exec.CodeExitError{Err: errors.New("exit status 7"), Code: 7}, ptrInt(7)},
		// A signal rides as -1; the CLI maps it and any nil to exit 1.
		{"signal", &exec.CodeExitError{Err: errors.New("signal: killed"), Code: -1}, ptrInt(-1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				serveTerminal(w, r, func(ctx context.Context, _ remotecommand.StreamOptions) error {
					return tc.err
				}, func() {}, 10*time.Millisecond, 250*time.Millisecond, nil)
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
			for {
				_, data, err := client.ReadMessage()
				if err != nil {
					t.Fatalf("no error frame: %v", err)
				}
				var msg api.TerminalMessage
				if err := json.Unmarshal(data, &msg); err != nil {
					t.Fatal(err)
				}
				if msg.Type != "error" {
					continue
				}
				if !strings.Contains(msg.Message, "exited with status") && tc.wantCode != nil {
					t.Fatalf("message %q names no status", msg.Message)
				}
				if msg.ExitCode == nil || *msg.ExitCode != *tc.wantCode {
					t.Fatalf("exit_code = %v, want %v", msg.ExitCode, tc.wantCode)
				}
				return
			}
		})
	}
}

func ptrInt(value int) *int {
	return &value
}
