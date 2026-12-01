package mcp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// NewRemoteServer registers API-backed tools and uses in-process HTTP dispatch
// to preserve the API's routing, authorization, and error handling.
func NewRemoteServer(api http.Handler) *sdk.Server {
	client := &Client{
		base: "http://hephaestus.internal",
		http: &http.Client{
			Transport:     handlerTransport{handler: api},
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
	server := newServer(client, false)
	server.AddReceivingMiddleware(func(next sdk.MethodHandler) sdk.MethodHandler {
		return func(ctx context.Context, method string, req sdk.Request) (sdk.Result, error) {
			// Streamable HTTP supplies headers from the current POST, including
			// when it reuses a session initialized by a different request.
			if call, ok := req.(*sdk.CallToolRequest); ok &&
				(call.Params.Name == "submit_job" || call.Params.Name == "submit_workflow") && call.Extra != nil {
				if token := call.Extra.Header.Get(gitTokenHeader); token != "" {
					ctx = context.WithValue(ctx, gitCredentialKey{}, gitCredential{
						secret: token, username: call.Extra.Header.Get("X-Heph-Git-Username"),
					})
				}
			}
			return next(ctx, method, req)
		}
	})
	return server
}

type handlerTransport struct {
	handler http.Handler
}

func (t handlerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	read, write := io.Pipe()
	ready := make(chan *http.Response, 1)
	stop := context.AfterFunc(r.Context(), func() {
		_ = write.CloseWithError(r.Context().Err())
	})
	w := &handlerResponse{header: make(http.Header), ready: ready, read: read, write: write}
	go func() {
		defer stop()
		defer func() {
			if recovered := recover(); recovered != nil {
				slog.Error("MCP API handler panicked", "path", r.URL.Path)
				w.WriteHeader(http.StatusInternalServerError)
				_ = write.CloseWithError(errors.New("MCP API handler failed"))
				return
			}
			w.WriteHeader(http.StatusOK)
			_ = write.Close()
		}()
		if r.Body != nil {
			defer r.Body.Close()
		}
		t.handler.ServeHTTP(w, r)
	}()
	select {
	case resp := <-ready:
		return resp, nil
	case <-r.Context().Done():
		_ = read.CloseWithError(r.Context().Err())
		return nil, r.Context().Err()
	}
}

// Stream API responses so bounded MCP tool output does not require buffering
// the complete upstream response, especially for job and workflow logs.
type handlerResponse struct {
	header http.Header
	ready  chan *http.Response
	read   *io.PipeReader
	write  *io.PipeWriter
	sent   bool
}

func (w *handlerResponse) Header() http.Header { return w.header }

func (w *handlerResponse) Flush() {
	w.WriteHeader(http.StatusOK)
}

func (w *handlerResponse) WriteHeader(status int) {
	if w.sent {
		return
	}
	w.sent = true
	w.ready <- &http.Response{
		Status:        fmt.Sprintf("%d %s", status, http.StatusText(status)),
		StatusCode:    status,
		Header:        w.header.Clone(),
		Body:          w.read,
		ContentLength: -1,
	}
}

func (w *handlerResponse) Write(data []byte) (int, error) {
	w.WriteHeader(http.StatusOK)
	return w.write.Write(data)
}
