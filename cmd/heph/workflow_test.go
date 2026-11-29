package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	heph "github.com/Bayes-Cluster/Next-Hephaestus/internal/mcp"
)

func TestWorkflowLifecycleCommands(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v1/workflows":
			_, _ = w.Write([]byte(`[{"name":"pipe","status":"Running"}]`))
		case "POST /api/v1/workflows/pipe/terminate":
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	client, err := heph.NewClient(server.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"ps"}, "Running"},
		{[]string{"ls"}, "Running"},
		{[]string{"cancel", "pipe"}, "Termination requested for pipe."},
	} {
		t.Run(tc.args[0], func(t *testing.T) {
			cmd := workflowCommand(func() (*heph.Client, error) { return client, nil })
			var out bytes.Buffer
			cmd.SetOut(&out)
			cmd.SetArgs(tc.args)
			if err := cmd.Execute(); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(out.String(), tc.want) {
				t.Errorf("output = %q, want %q", out.String(), tc.want)
			}
		})
	}
}
