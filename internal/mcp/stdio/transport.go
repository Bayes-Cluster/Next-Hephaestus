package stdio

import (
	"context"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/client"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// Run serves stdio MCP and releases workflow waits when the peer disconnects.
func Run(ctx context.Context, c *client.Client, transport sdk.Transport) error {
	lifetime, disconnect := context.WithCancel(ctx)
	defer disconnect()
	server := NewServer(c)
	server.AddReceivingMiddleware(func(next sdk.MethodHandler) sdk.MethodHandler {
		return func(ctx context.Context, method string, req sdk.Request) (sdk.Result, error) {
			call, ok := req.(*sdk.CallToolRequest)
			if !ok || call.Params == nil || call.Params.Name != "wait_for_workflow" {
				return next(ctx, method, req)
			}
			ctx, cancel := context.WithCancel(ctx)
			defer cancel()
			stop := context.AfterFunc(lifetime, cancel)
			defer stop()
			if lifetime.Err() != nil {
				cancel()
			}
			return next(ctx, method, req)
		}
	})
	return server.Run(ctx, disconnectTransport{Transport: transport, disconnect: disconnect})
}

type disconnectTransport struct {
	sdk.Transport
	disconnect context.CancelFunc
}

func (t disconnectTransport) Connect(ctx context.Context) (sdk.Connection, error) {
	conn, err := t.Transport.Connect(ctx)
	if err != nil {
		return nil, err
	}
	return disconnectConnection{Connection: conn, disconnect: t.disconnect}, nil
}

type disconnectConnection struct {
	sdk.Connection
	disconnect context.CancelFunc
}

func (c disconnectConnection) Read(ctx context.Context) (jsonrpc.Message, error) {
	msg, err := c.Connection.Read(ctx)
	// The SDK drains in-flight calls after EOF, so cancel before returning it.
	if err != nil {
		c.disconnect()
	}
	return msg, err
}
