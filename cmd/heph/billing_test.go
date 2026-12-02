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
			root.AddCommand(billingCommand(func() (*heph.Client, error) { return c, nil }))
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

func TestReadCommands(t *testing.T) {
	for _, tc := range []struct {
		args                        []string
		path, query, response, want string
	}{
		{[]string{"data", "export-get", "ex-1"}, "/exports/ex-1", "", `{"id":"ex-1","status":"Failed","error_message":"export failed"}`, "ex-1"},
		{[]string{"artifact", "get", "a-1"}, "/artifacts/a-1", "", `{"id":"a-1","owner":"alice","name":"model"}`, "alice/model"},
		{[]string{"billing", "ledger", "--limit", "2", "--offset", "3"}, "/billing/ledger", "limit=2&offset=3", `{"entries":[{"entry_type":"grant"}],"total":7}`, "7 total"},
		{[]string{"billing", "usage", "--from", "2026-01-01T00:00:00+01:00"}, "/billing/usage", "from=2026-01-01T00%3A00%3A00%2B01%3A00&to=", `{"buckets":[{"workload_name":"training"}]}`, "training"},
	} {
		t.Run(tc.args[0]+"/"+tc.args[1], func(t *testing.T) {
			endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/api/v1"+tc.path || r.URL.RawQuery != tc.query {
					t.Errorf("unexpected request %s %s", r.Method, r.URL)
				}
				_, _ = io.WriteString(w, tc.response)
			}))
			defer endpoint.Close()
			c, err := heph.NewClient(endpoint.URL, nil)
			if err != nil {
				t.Fatal(err)
			}
			client := func() (*heph.Client, error) { return c, nil }
			root := &cobra.Command{Use: "heph"}
			root.AddCommand(dataCommand(client), artifactCommand(client), billingCommand(client))
			var output bytes.Buffer
			root.SetOut(&output)
			root.SetArgs(tc.args)
			if err := root.Execute(); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(output.String(), tc.want) {
				t.Fatalf("output %q does not contain %q", output.String(), tc.want)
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
