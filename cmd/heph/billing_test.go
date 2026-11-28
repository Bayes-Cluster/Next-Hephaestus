package main

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	heph "github.com/Bayes-Cluster/Next-Hephaestus/internal/mcp"
)

func TestBillingCommand(t *testing.T) {
	root := newRoot()
	command, _, err := root.Find([]string{"billing"})
	if err != nil || command.Name() != "billing" {
		t.Fatal("billing command missing")
	}
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/api/v1/billing/summary" || r.Header.Get("Authorization") != "Bearer fixture" {
			t.Error("unexpected billing request")
			w.WriteHeader(400)
			return
		}
		_, _ = io.WriteString(w, `{"mode":"prepaid","balance_micros":125,"breakdown":[]}`)
	}))
	defer endpoint.Close()
	c, err := heph.NewClient(endpoint.URL, func(context.Context) (string, string, error) { return "fixture", "", nil })
	if err != nil {
		t.Fatal(err)
	}
	cmd := jsonCommand(func() (*heph.Client, error) { return c, nil }, "billing", "", (*heph.Client).BillingSummary)
	var output bytes.Buffer
	cmd.SetOut(&output)
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), `"balance_micros": 125`) {
		t.Fatalf("billing output: %s", output.String())
	}
}
