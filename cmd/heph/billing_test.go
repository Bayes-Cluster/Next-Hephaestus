package main

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	heph "github.com/Bayes-Cluster/Next-Hephaestus/internal/client"
	"github.com/spf13/cobra"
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
		_, _ = io.WriteString(w, `{"mode":"prepaid","balance_micros":10000000,"breakdown":[]}`)
	}))
	defer endpoint.Close()
	c, err := heph.NewClient(endpoint.URL, func(context.Context) (string, string, error) { return "fixture", "", nil })
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name string
		args []string
		want string
	}{
		{"rendered", []string{"billing"}, "$10.00"},
		{"json before command", []string{"--json", "billing"}, `"balance_micros": 10000000`},
		{"json after command", []string{"billing", "--json"}, `"balance_micros": 10000000`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			root := newRoot()
			original, _, _ := root.Find([]string{"billing"})
			root.RemoveCommand(original)
			root.AddCommand(jsonCommand(func() (*heph.Client, error) { return c, nil }, "billing", "", (*heph.Client).BillingSummary))
			var output bytes.Buffer
			root.SetOut(&output)
			root.SetArgs(tt.args)
			if err := root.Execute(); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(output.String(), tt.want) || strings.Contains(output.String(), "\x1b") {
				t.Fatalf("billing output: %q", output.String())
			}
		})
	}
}

func TestJSONFlagInherited(t *testing.T) {
	root := newRoot()
	if root.PersistentFlags().Lookup("json") == nil {
		t.Fatal("root is missing persistent --json")
	}
	var check func(*cobra.Command)
	check = func(parent *cobra.Command) {
		for _, child := range parent.Commands() {
			if child.LocalNonPersistentFlags().Lookup("json") != nil || child.PersistentFlags().Lookup("json") != nil {
				t.Errorf("%s defines a local --json", child.CommandPath())
			}
			check(child)
		}
	}
	check(root)
}
