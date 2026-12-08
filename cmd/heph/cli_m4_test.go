package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"strings"
	"testing"
	"time"

	heph "github.com/Bayes-Cluster/Next-Hephaestus/internal/client"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	"github.com/spf13/cobra"
)

// The token command's guard hook chains to the root's PersistentPreRun instead of replacing
// it, so token commands keep the progress context.
func TestTokenHookChainsToRoot(t *testing.T) {
	// The binary sets this global in main; the test must not depend on another test having set it.
	defer func(previous bool) { cobra.EnableTraverseRunHooks = previous }(cobra.EnableTraverseRunHooks)
	cobra.EnableTraverseRunHooks = true
	root := &cobra.Command{Use: "heph", SilenceErrors: true, SilenceUsage: true}
	var hooked bool
	root.PersistentPreRun = func(cmd *cobra.Command, _ []string) { hooked = true }
	root.AddCommand(tokenCommand(func() (*heph.Client, error) { return nil, errors.New("no client in test") }))
	root.SetArgs([]string{"token", "create", "--name", "x", "--expires-in", "60m"})
	root.Execute()
	if !hooked {
		t.Fatal("token create did not run the root PersistentPreRun")
	}
}

// Only the transient server codes and connection-level failures retry in --watch; a decoded
// permanent code and a credential failure end the watch.
func TestSyncTransient(t *testing.T) {
	for _, tc := range []struct {
		err       error
		transient bool
	}{
		{api.Error{Code: "BAD_GATEWAY", Message: "workspace sync failed"}, true},
		{api.Error{Code: "UNAVAILABLE", Message: "busy"}, true},
		{api.Error{Code: "NOT_READY", Message: "DevPod is resuming"}, true},
		{api.Error{Code: "NOT_FOUND", Message: "no such devpod"}, false},
		{api.Error{Code: "FORBIDDEN", Message: "denied"}, false},
		{&url.Error{Op: "Put", URL: "http://x", Err: &net.OpError{Op: "dial", Err: errors.New("connection refused")}}, true},
		{fmt.Errorf("Put %q: connection refused", "http://x"), false},
		{io.EOF, true},
		{errors.New("oauth2: token expired"), false},
		// A proxy's bodiless gateway rejection is the proxy, not the workload: the typed
		// status answers, not the message's text.
		{&heph.StatusError{Status: 502, Text: "server returned HTTP 502 Bad Gateway"}, true},
		{&heph.StatusError{Status: 503, Text: "server returned HTTP 503 Service Unavailable"}, true},
		{&heph.StatusError{Status: 500, Text: "server returned HTTP 500 Internal Server Error"}, false},
		{&heph.StatusError{Status: 404, Text: "server returned HTTP 404 Not Found"}, false},
		{errors.New("server returned HTTP 502 Bad Gateway"), false},
	} {
		if got := heph.IsTransient(tc.err); got != tc.transient {
			t.Errorf("IsTransient(%v) = %v", tc.err, got)
		}
	}
}

// The flavor table prices every flavor from the server's estimate with the rate currency, and
// ledger and usage rows show currency amounts instead of raw micros.
func TestRenderMoney(t *testing.T) {
	estimate := int64(1_234_567)
	direct := estimate
	row := flavorRow(api.FlavorInfo{Name: "cpu", CPU: "1", Memory: "1Gi", SupportedKinds: []string{"job"},
		RateCurrency: "USD", EstimatedHourlyRateMicros: &estimate, HourlyRateMicros: nil})
	// Card-billed flavors carry no direct rate: the estimate must still show one.
	if !strings.Contains(row[4], "/hr") || !strings.Contains(row[5], "/mo") {
		t.Fatalf("card-billed flavor row shows --: %v", row)
	}
	if row[4] != "$1.23/hr" || row[5] != "$901.23/mo" {
		t.Fatalf("flavor rates = %q, %q", row[4], row[5])
	}
	row = flavorRow(api.FlavorInfo{Name: "gpu", CPU: "1", Memory: "1Gi", SupportedKinds: []string{"job"},
		RateCurrency: "EUR", EstimatedHourlyRateMicros: &direct})
	if !strings.HasPrefix(row[4], "EUR ") {
		t.Fatalf("flavor rate ignored the rate currency: %q", row[4])
	}
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	render := func(value any) string {
		t.Helper()
		var out bytes.Buffer
		if err := newTerminalRenderer(&out, now).write(value); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	ledger := render(api.BillingLedger{Entries: []api.LedgerEntry{{CreatedAt: now, EntryType: "topup", TenantID: "alice", AmountMicros: 12_345_678, BalanceAfterMicros: -500_000}}, Total: 1, Currency: "USD"})
	if strings.Contains(ledger, "micros") || !strings.Contains(ledger, "$12.35") || !strings.Contains(ledger, "-$0.50") {
		t.Fatalf("ledger rows are not currency amounts: %s", ledger)
	}
	usage := render(api.BillingUsage{Buckets: []api.UsageBucket{{WorkloadKind: "job", CostMicros: 1_000_000}}, Currency: "USD"})
	if strings.Contains(usage, "micros") || !strings.Contains(usage, "$1.00") {
		t.Fatalf("usage rows are not currency amounts: %s", usage)
	}
}

// The client's code-less gateway rejection carries its status as data, and the message keeps
// the format callers printed for years.
func TestStatusError(t *testing.T) {
	err := &heph.StatusError{Status: 502, Text: "server returned HTTP 502 Bad Gateway"}
	if err.Error() != "server returned HTTP 502 Bad Gateway" {
		t.Fatalf("message = %q", err.Error())
	}
	var status *heph.StatusError
	if !errors.As(error(err), &status) || status.Status != 502 {
		t.Fatalf("errors.As lost the status: %+v", status)
	}
}
