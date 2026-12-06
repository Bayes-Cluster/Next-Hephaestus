package client

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// An omitted page (0) reaches REST as an absent parameter, which the server reads as its own
// default, instead of as limit=0 which it refuses.
func TestBillingLedgerOmitsEmptyPage(t *testing.T) {
	var query string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query = r.URL.RawQuery
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"entries":[],"total":0}`))
	}))
	defer server.Close()
	client, err := NewClient(server.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.BillingLedger(t.Context(), "", 0, 0); err != nil {
		t.Fatal(err)
	}
	if query != "" {
		t.Fatalf("query = %q, want no parameters at all", query)
	}
}
