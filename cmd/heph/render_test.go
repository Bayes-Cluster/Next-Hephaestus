package main

import (
	"bytes"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/storage"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	"golang.org/x/term"
)

func TestTerminalRendering(t *testing.T) {
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	created := now.Add(-12 * time.Second)
	rate := int64(70_000)
	for _, tt := range []struct {
		name  string
		value any
		want  []string
	}{
		{"flavors", []api.FlavorInfo{{Name: "cpu-small", CPU: "500m", Memory: "2Gi", EstimatedHourlyRateMicros: &rate, RateCurrency: "USD", SupportedKinds: []string{"job"}}}, []string{"Name", "Rate/hr", "cpu-small", "2 GiB", "$0.07/hr", "job"}},
		{"jobs", []api.JobInfo{{Name: "example", Status: "Running", CreatedAt: &created, Pods: []api.PodStatusInfo{{Phase: "Running"}}}}, []string{"Pods", "example", "Running", "12s ago"}},
		{"devpods empty", []api.DevPodInfo{}, []string{"No DevPods yet.", "heph dev create <name>"}},
		{"job metrics", api.WorkloadMetrics{Pods: []api.PodMetrics{
			{Pod: "worker-0", Status: "Running", Sample: &api.MetricsSample{CPUMillicores: 250, MemoryBytes: 1024, SampledAt: created}},
			{Pod: "worker-1", Status: "Pending"},
		}}, []string{"Metrics", "worker-0", "250m", "1 KiB", "12s ago", "worker-1", "Pending"}},
		{"empty job metrics", api.WorkloadMetrics{}, []string{"Metrics", "No metric samples yet."}},
		{"training metrics", storage.MetricsPage{Points: []storage.TFScalar{{Tag: "loss", Step: 7, WallTime: float64(created.Unix()), Value: 0.31}}, Collection: "complete"}, []string{"Training metrics (1 point, collection complete)", "Tag", "Step", "Wall Time", "Value", "loss", "7", "12s ago", "0.31"}},
		{"training metrics empty", storage.MetricsPage{Collection: "pending"}, []string{"Training metrics (0 points, collection pending)", "No training metric points yet."}},
		{"devpod metrics", devPodDetails{DevPodInfo: api.DevPodInfo{Name: "workspace"}, Metrics: api.WorkloadMetrics{Pods: []api.PodMetrics{{Pod: "workspace-0", Status: "Pending"}}}}, []string{"DevPod", "workspace", "Metrics", "Sampled", "workspace-0", "Pending"}},
		{"job summary", api.JobInfo{Name: "example", Kind: "job", Status: "Queued"}, []string{"Job", "example", "job", "Status", "Queued"}},
		{"groups", []api.GroupMembership{{ID: "lab", Role: "member", Default: true}, {ID: "research", Role: "admin"}}, []string{"Name", "Role", "Default", "lab", "member", "default", "research", "admin", "--"}},
		{"groups empty", []api.GroupMembership{}, []string{"No groups yet.", "Ask a platform administrator to add you to one."}},
		{"ledger", api.BillingLedger{Total: 1, Currency: "USD", Entries: []api.LedgerEntry{{EntryType: "charge", TenantID: "alice", AmountMicros: -120}}}, []string{"Member", "alice", "$0.00", "1 total"}},
		{"billing", api.BillingSummary{GroupID: "lab", Mode: "prepaid", BalanceMicros: 2_000_000}, []string{"Billing", "Group", "lab", "$2.00"}},
		{"job diagnostics", api.JobInfo{Admission: &api.AdmissionInfo{Reason: "Pending", Message: "waiting for quota"}, Pods: []api.PodStatusInfo{{Name: "worker", Phase: "Failed", Reason: "OOMKilled"}}}, []string{"Admission", "Pending", "waiting for quota", "Pods", "worker", "Failed", "OOMKilled"}},
		{"identity", api.UserInfo{Username: "alice", Namespace: "u-alice", BillingMode: "showback"}, []string{"Identity", "alice", "u-alice", "Billing Mode", "showback", "└"}},
		{"data", api.DataListing{Objects: []api.DataObject{{Path: "models/run.json", Size: 1229}}, Prefixes: []string{"models/archive/"}}, []string{"Type/Size", "models/run.json", "1.2 KiB", "models/archive/"}},
		{"volume", api.VolumeInfo{Name: "workspace", Size: "20Gi", Phase: "Bound"}, []string{"Volume", "workspace", "20 GiB", "Bound", "Mounted By"}},
		{"artifacts", api.ArtifactPage{Total: 3, Artifacts: []api.Artifact{
			{Name: "training", Owner: "alice", Type: "dataset", Tags: []string{"nlp"}, Versions: []api.ArtifactVersion{{Version: 1, Status: "private"}, {Version: 2, Status: "approved"}}},
			{Name: "weights", Owner: "bob", Type: "model"},
		}}, []string{"3 total", "Artifact", "Type", "Versions", "Tags", "ID", "alice/training", "dataset", "v1 private, v2 approved", "nlp", "bob/weights", "model", "--"}},
		{"artifacts empty", api.ArtifactPage{}, []string{"No artifacts yet."}},
		{"artifact", api.Artifact{Name: "training", Owner: "alice", Type: "dataset", Description: "Payments", Tags: []string{"nlp", "finance"}, Versions: []api.ArtifactVersion{{Version: 1, Status: "private"}}}, []string{"alice/training", "dataset", "Payments", "nlp, finance", "v1", "private"}},
		{"artifact version", api.ArtifactVersion{Name: "training", Owner: "alice", Type: "dataset", Version: 2, Status: "copying"}, []string{"alice/training", "v2", "copying"}},
		{"artifact import", api.ArtifactImport{Job: "import-1", Version: api.ArtifactVersion{Name: "training", Owner: "alice", Version: 1}}, []string{"alice/training", "v1", "import-1"}},
		{"workflow nodes", api.WorkflowInfo{Name: "pipeline", Status: "Succeeded", Nodes: []api.WorkflowNode{{Name: "training", Phase: "Succeeded"}}}, []string{"Workflow", "pipeline", "Nodes", "training", "Succeeded"}},
		{"quota", api.QuotaResponse{ClusterQueue: api.QueueInfo{Name: "cpu", NominalQuota: map[string]map[string]string{"default": {"memory": "20Gi"}}}}, []string{"Queue", "Nominal", "Used", "Reserved", "20 GiB"}},
		{"events", []api.PlatformEvent{{ID: 7, Kind: "job.succeeded", ResourceKind: "job", ResourceName: "example", Message: "Finished", CreatedAt: created}}, []string{"Resource", "job/example", "Finished", "12s ago"}},
		{"group roster", api.Group{ID: "lab", DisplayName: "Lab", Members: []api.GroupMember{{Username: "riley", Role: "admin"}, {Username: "sage", Role: "member"}}}, []string{"Member", "Role", "riley", "admin", "sage", "member"}},
		{"storage classes", []config.StorageClass{{Name: "local-path", AllowExpansion: true, Default: true, Description: "Node-local"}, {Name: "fixed", Description: "Cannot grow"}}, []string{"Name", "Expansion", "Default", "local-path", "yes", "default", "Node-local", "fixed", "no"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var out bytes.Buffer
			renderer := newTerminalRenderer(&out, now)
			if err := renderer.write(tt.value); err != nil {
				t.Fatal(err)
			}
			for _, want := range tt.want {
				if !strings.Contains(out.String(), want) {
					t.Errorf("output %q does not contain %q", out.String(), want)
				}
			}
			if strings.ContainsAny(out.String(), "\x1b\t") {
				t.Fatalf("non-TTY output contains control characters: %q", out.String())
			}
		})
	}
}

func Example_terminalRenderer() {
	rate := int64(70_000)
	var out bytes.Buffer
	renderer := newTerminalRenderer(&out, time.Time{})
	_ = renderer.write([]api.FlavorInfo{{Name: "cpu-small", CPU: "2", Memory: "4Gi", EstimatedHourlyRateMicros: &rate, RateCurrency: "USD", SupportedKinds: []string{"job"}}})
	fmt.Print(out.String())
	// Output:
	// ┌───────────┬─────┬────────┬─────┬──────────┬─────────────┬───────┐
	// │ Name      │ CPU │ Memory │ GPU │ Rate/hr  │ ~rate/month │ Kinds │
	// ├───────────┼─────┼────────┼─────┼──────────┼─────────────┼───────┤
	// │ cpu-small │ 2   │ 4 GiB  │ 0   │ $0.07/hr │ $51.10/mo   │ job   │
	// └───────────┴─────┴────────┴─────┴──────────┴─────────────┴───────┘
}

func TestSourceHelpShowsSecretKeys(t *testing.T) {
	root := newRoot()
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetArgs([]string{"data", "source", "add", "--json", "--help"})
	if err := root.Execute(); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"ACCESS_KEY_ID", "SECRET_ACCESS_KEY", "--json"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("help does not contain %q", want)
		}
	}
}

func TestTerminalStatusStyling(t *testing.T) {
	if !term.IsTerminal(int(os.Stdout.Fd())) {
		t.Skip("requires a terminal")
	}
	t.Setenv("TERM", "xterm-256color")
	if _, disabled := os.LookupEnv("NO_COLOR"); !disabled {
		renderer := newTerminalRenderer(os.Stdout, time.Time{})
		status := renderer.badge("Running")
		if !renderer.color || !strings.Contains(status, "\x1b[") || !strings.Contains(status, "Running") {
			t.Fatalf("terminal status styling missing: %q", status)
		}
	}
	t.Setenv("NO_COLOR", "1")
	if status := newTerminalRenderer(os.Stdout, time.Time{}).badge("Running"); status != "Running" {
		t.Fatalf("NO_COLOR left renderer styling enabled: %q", status)
	}
}
