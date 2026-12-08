package stdio

import (
	"context"
	"net"
	"strings"
	"testing"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/client"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/mcp"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

type stubService struct{ mcp.Service }

// listTools runs a server over an in-memory pipe and lists the tools it advertises.
func listTools(t *testing.T, server *sdk.Server) []*sdk.Tool {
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
	return list.Tools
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
			for _, tool := range listTools(t, server) {
				if !mcp.HasRow(tool.Name) {
					t.Errorf("tool %s has no row in the tool table", tool.Name)
				}
			}
		})
	}
}

// The hints corrected on issue #96 must survive refactors: removing a member is destructive,
// and the patch-style lifecycle tools repeat harmlessly.
func TestCorrectedToolAnnotations(t *testing.T) {
	tools := map[string]*sdk.Tool{}
	for _, tool := range listTools(t, mcp.NewServer(stubService{}, nil)) {
		tools[tool.Name] = tool
	}
	for name, want := range map[string]struct{ destructive, idempotent bool }{
		"remove_group_member":      {destructive: true},
		"set_default_group":        {idempotent: true},
		"set_group_member":         {idempotent: true},
		"start_devpod":             {idempotent: true},
		"stop_devpod":              {destructive: true, idempotent: true},
		"update_devpod":            {idempotent: true},
		"update_artifact":          {idempotent: true},
		"resize_volume":            {idempotent: true},
		"save_job_artifact":        {idempotent: true},
		"get_job_training_metrics": {idempotent: true},
	} {
		tool, found := tools[name]
		if !found {
			t.Errorf("tool %s is not advertised", name)
			continue
		}
		if tool.Annotations == nil {
			t.Errorf("tool %s has no annotations", name)
			continue
		}
		if got := tool.Annotations.DestructiveHint != nil && *tool.Annotations.DestructiveHint; got != want.destructive {
			t.Errorf("tool %s destructive = %v, want %v", name, got, want.destructive)
		}
		if got := tool.Annotations.IdempotentHint; got != want.idempotent {
			t.Errorf("tool %s idempotent = %v, want %v", name, got, want.idempotent)
		}
	}
}

// The server instructions reach clients at initialize.
func TestServerInstructions(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	serverPipe, clientPipe := net.Pipe()
	defer clientPipe.Close()
	go func() {
		_ = mcp.NewServer(stubService{}, nil).Run(ctx, &sdk.IOTransport{Reader: serverPipe, Writer: serverPipe})
	}()
	session, err := sdk.NewClient(&sdk.Implementation{Name: "instructions-test"}, nil).
		Connect(ctx, &sdk.IOTransport{Reader: clientPipe, Writer: clientPipe}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	instructions := session.InitializeResult().Instructions
	for _, want := range []string{"whoami", "list_groups", "wait_for_job", "workspace:/path"} {
		if !strings.Contains(instructions, want) {
			t.Errorf("instructions lack %q: %q", want, instructions)
		}
	}
}
