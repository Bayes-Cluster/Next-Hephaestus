package main

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	heph "github.com/Bayes-Cluster/Next-Hephaestus/internal/client"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	"github.com/gorilla/websocket"
)

func TestDevPodExecRejectsStreamingCaptureFlags(t *testing.T) {
	for _, flag := range []string{"--timeout=1", "--max-output-bytes=1"} {
		t.Run(flag, func(t *testing.T) {
			cmd := devPodExecCommand(func() (*heph.Client, error) {
				t.Fatal("client initialized before flags were validated")
				return nil, nil
			})
			cmd.SetArgs([]string{"-i", flag, "studio", "--", "cat"})
			if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), strings.Split(flag, "=")[0]) {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}
}

func TestDevPodExecCompletion(t *testing.T) {
	for _, outcome := range []string{"done", "interrupted", "canceled"} {
		t.Run(outcome, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.RawQuery != "stream=exec" || r.Header.Get("Authorization") != "Bearer fixture" {
					t.Error("unexpected exec URL or authorization")
				}
				upgrader := websocket.Upgrader{}
				conn, err := upgrader.Upgrade(w, r, nil)
				if err != nil {
					t.Error(err)
					return
				}
				defer conn.Close()
				var start api.TerminalStart
				if err := conn.ReadJSON(&start); err != nil || start.Type != "start" || start.Workdir != "/workspace/test dir" ||
					strings.Join(start.Command, "|") != "echo|inline argument" || !start.TTY || start.Stdin {
					t.Errorf("unexpected start frame: %+v, %v", start, err)
					return
				}
				switch outcome {
				case "done":
					_ = conn.WriteJSON(api.TerminalMessage{Type: "done"})
				case "interrupted":
					_ = conn.WriteMessage(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""))
				case "canceled":
					cancel()
				}
			}))
			defer server.Close()
			client, err := heph.NewClient(server.URL, func(context.Context) (string, string, error) {
				return "fixture", "", nil
			})
			if err != nil {
				t.Fatal(err)
			}
			cmd := devPodExecCommand(func() (*heph.Client, error) { return client, nil })
			cmd.SetOut(io.Discard)
			cmd.SetErr(io.Discard)
			cmd.SetArgs([]string{"-t", "-w", "/workspace/test dir", "studio", "--", "echo", "inline argument"})
			err = cmd.ExecuteContext(ctx)
			switch outcome {
			case "done":
				if err != nil {
					t.Fatal(err)
				}
			case "interrupted":
				if err == nil || !strings.Contains(err.Error(), "interrupted before completion") {
					t.Fatalf("unexpected interruption result: %v", err)
				}
			case "canceled":
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("unexpected cancellation result: %v", err)
				}
			}
		})
	}
}
