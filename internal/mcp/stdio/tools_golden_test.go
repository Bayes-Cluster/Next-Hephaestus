package stdio_test

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/client"
	stdio "github.com/Bayes-Cluster/Next-Hephaestus/internal/mcp/stdio"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// The seven tools this card adds answer over stdio through the same REST routes, with the
// ledger's omitted page normalized before the client is called.
func TestStdioNewToolGoldens(t *testing.T) {
	var ledgerQuery string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		switch {
		case strings.HasSuffix(path, "/retry-recovery"):
			w.WriteHeader(http.StatusNoContent)
		case strings.Contains(path, "/job-history/") && strings.HasSuffix(path, "/metrics"):
			w.Write([]byte(`{"points":[{"tag":"loss","step":1,"wall_time":1,"value":0.5}],"collection":"complete"}`))
		case strings.Contains(path, "/job-history/"):
			w.Write([]byte(`{"job":"import-1","version":{"id":"v9","artifact_id":"a1","owner":"alice","name":"weights","type":"model","version":3,"status":"private","import":{"status":"importing"}}}`))
		case strings.HasPrefix(path, "/api/v1/artifacts/"):
			w.Write([]byte(`{"id":"a1","owner":"alice","name":"weights","type":"model","description":"","tags":[],"versions":[{"id":"v9","artifact_id":"a1","owner":"alice","name":"weights","type":"model","version":3,"status":"private"}]}`))
		case strings.HasPrefix(path, "/api/v1/exports/"):
			w.Write([]byte(`{"id":"exp-1","tenant_id":"t1","source_type":"workspace","source_name":"demo","source_path":"/workspace","destination":"s3://lake/out","status":"failed","attempts":1,"object_count":0,"bytes_transferred":0,"created_at":"2026-12-06T00:00:00Z","updated_at":"2026-12-06T00:00:00Z"}`))
		case path == "/api/v1/billing/ledger":
			ledgerQuery = r.URL.RawQuery
			w.Write([]byte(`{"entries":[{"id":"entry-1","group_id":"lab","entry_type":"topup","amount_micros":5000000,"balance_after_micros":5000000,"note":"","created_by":"alice","created_at":"2026-12-06T00:00:00Z"}],"total":1,"currency":"USD"}`))
		case path == "/api/v1/billing/usage":
			w.Write([]byte(`{"buckets":[],"currency":"USD"}`))
		case strings.HasSuffix(path, "/wait"):
			w.Write([]byte(`{"name":"studio","uid":"d1","status":"Running","ports":[],"created_at":"2026-12-06T00:00:00Z","last_active_at":"2026-12-06T00:00:00Z","started_at":"2026-12-06T00:00:00Z","idle_timeout_minutes":30,"max_runtime_minutes":0}`))
		case path == "/api/v1/secrets":
			w.Write([]byte(`[]`))
		default:
			w.Write([]byte(`{}`))
		}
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
	session, err := sdk.NewClient(&sdk.Implementation{Name: "stdio-golden-test"}, nil).
		Connect(ctx, &sdk.IOTransport{Reader: clientPipe, Writer: clientPipe}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()

	call := func(name string, args map[string]any) (string, bool) {
		t.Helper()
		result, err := session.CallTool(ctx, &sdk.CallToolParams{Name: name, Arguments: args})
		if err != nil || len(result.Content) == 0 {
			t.Fatalf("%s: %+v, %v", name, result, err)
		}
		return result.Content[0].(*sdk.TextContent).Text, result.IsError
	}

	got, failed := call("get_artifact", map[string]any{"id": "a1"})
	if failed || !strings.Contains(got, `"name":"weights"`) || strings.Contains(got, `"tags":null`) {
		t.Fatalf("get_artifact = %s (error %v)", got, failed)
	}
	got, failed = call("save_job_artifact", map[string]any{"uid": "u1", "name": "weights", "type": "model", "idempotency_key": "golden"})
	if failed || !strings.Contains(got, `"job":"import-1"`) {
		t.Fatalf("save_job_artifact = %s (error %v)", got, failed)
	}
	got, failed = call("retry_archive_recovery", map[string]any{"id": "a1", "version": 1})
	if failed || !strings.Contains(got, `"status":"recovery_requested"`) {
		t.Fatalf("retry_archive_recovery = %s (error %v)", got, failed)
	}
	got, failed = call("get_export", map[string]any{"id": "exp-1"})
	if failed || !strings.Contains(got, `"destination":"s3://lake/out"`) {
		t.Fatalf("get_export = %s (error %v)", got, failed)
	}
	got, failed = call("wait_for_devpod", map[string]any{"name": "studio", "timeout_seconds": 300})
	if failed || !strings.Contains(got, `"status":"Running"`) {
		t.Fatalf("wait_for_devpod = %s (error %v)", got, failed)
	}
	got, failed = call("get_billing_ledger", map[string]any{"group": "lab"})
	if failed || !strings.Contains(got, `"total":1`) || !strings.Contains(got, `"currency":"USD"`) {
		t.Fatalf("get_billing_ledger = %s (error %v)", got, failed)
	}
	// The normalization turned the omitted limit into 50 before the client ran.
	if !strings.Contains(ledgerQuery, "limit=50") || strings.Contains(ledgerQuery, "limit=0") {
		t.Fatalf("ledger query = %q, want limit=50", ledgerQuery)
	}
	got, failed = call("get_billing_usage", map[string]any{"group": "lab"})
	if failed || !strings.Contains(got, `"currency":"USD"`) {
		t.Fatalf("get_billing_usage = %s (error %v)", got, failed)
	}
	got, failed = call("get_job_training_metrics", map[string]any{"uid": "u1"})
	if failed || !strings.Contains(got, `"tag":"loss"`) || !strings.Contains(got, `"collection":"complete"`) || strings.Contains(got, `"points":null`) {
		t.Fatalf("get_job_training_metrics = %s (error %v)", got, failed)
	}

	// The payloads stay decodable into the API types they advertise.
	var artifact struct {
		Name     string `json:"name"`
		Versions []struct {
			Status string `json:"status"`
		} `json:"versions"`
	}
	got, _ = call("get_artifact", map[string]any{"id": "a1"})
	if err := json.Unmarshal([]byte(got), &artifact); err != nil || artifact.Name != "weights" || len(artifact.Versions) != 1 {
		t.Fatalf("artifact decode = %+v, %v", artifact, err)
	}

	// A path as a name is refused by the client itself, before any request, with the code.
	got, failed = call("get_artifact", map[string]any{"id": "../etc"})
	if !failed || !strings.Contains(got, "INVALID_ARGUMENT: invalid resource name") {
		t.Fatalf("get_artifact with a path name = %s (error %v), want the coded refusal", got, failed)
	}
}
