package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/client"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/storage"
	"github.com/spf13/cobra"
)

// The metrics command follows the server's pagination until every point is fetched, reports
// the last page's collection status, and prints the merged page as JSON under --json.
func TestMetricsCommandFollowsPages(t *testing.T) {
	var uris []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		uris = append(uris, r.URL.RequestURI())
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Query().Get("after") == "" {
			_, _ = w.Write([]byte(`{"points":[{"tag":"loss","step":1,"wall_time":1,"value":0.5}],"next":"cGFnZTI","collection":"pending"}`))
			return
		}
		_, _ = w.Write([]byte(`{"points":[{"tag":"loss","step":2,"wall_time":2,"value":0.25}],"collection":"complete"}`))
	}))
	defer server.Close()
	c, err := client.NewClient(server.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	page, err := allMetrics(t.Context(), c, "train-1", "lab")
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Points) != 2 || page.Points[1].Step != 2 || page.Collection != "complete" || page.Next != "" {
		t.Fatalf("merged page = %+v", page)
	}
	if len(uris) != 2 || uris[0] != "/api/v1/job-history/train-1/metrics?group=lab" ||
		uris[1] != "/api/v1/job-history/train-1/metrics?after=cGFnZTI&group=lab" {
		t.Fatalf("requested %q", uris)
	}

	var out bytes.Buffer
	cmd := &cobra.Command{}
	cmd.Flags().Bool("json", false, "")
	cmd.SetOut(&out)
	cmd.Flags().Set("json", "true")
	if err := printOutput(cmd, page); err != nil {
		t.Fatal(err)
	}
	var got storage.MetricsPage
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatalf("json output %q: %v", out.String(), err)
	}
	if len(got.Points) != 2 || got.Collection != "complete" {
		t.Fatalf("json page = %+v", got)
	}
}
