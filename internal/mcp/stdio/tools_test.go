package stdio

import (
	"context"
	"net"
	"testing"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/client"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/mcp"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

type stubService struct{ mcp.Service }

// listToolNames runs a server over an in-memory pipe and lists the tools it advertises.
func listToolNames(t *testing.T, server *sdk.Server) []string {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	serverPipe, clientPipe := net.Pipe()
	defer clientPipe.Close()
	go func() { _ = server.Run(ctx, &sdk.IOTransport{Reader: serverPipe, Writer: serverPipe}) }()
	session, err := sdk.NewClient(&sdk.Implementation{Name: "table-test"}, nil).
		Connect(ctx, &sdk.IOTransport{Reader: clientPipe, Writer: clientPipe}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	list, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(list.Tools))
	for _, tool := range list.Tools {
		names = append(names, tool.Name)
	}
	return names
}

// Building a server panics on a table row that is missing, and this test asserts the reverse
// direction too: every tool either server advertises carries its row in the table.
func TestToolTableCoversBothServers(t *testing.T) {
	for name, server := range map[string]*sdk.Server{
		"remote": mcp.NewServer(stubService{}, nil),
		// The zero Client only backs registration; no tool runs in this test.
		"stdio": NewServer(&client.Client{}),
	} {
		t.Run(name, func(t *testing.T) {
			for _, tool := range listToolNames(t, server) {
				if !mcp.HasRow(tool) {
					t.Errorf("tool %s has no row in the tool table", tool)
				}
			}
		})
	}
}
