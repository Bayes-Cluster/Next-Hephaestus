package k8s

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/store"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
	ktesting "k8s.io/client-go/testing"
)

func sweepWorkflow(name, uid string, age time.Duration, marker bool, deleting bool) *unstructured.Unstructured {
	annotations := map[string]any{}
	if marker {
		annotations[inputsPendingAnnotation] = name
	}
	obj := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": workflowVersion, "kind": "Workflow",
		"metadata": map[string]any{"name": name, "namespace": "u-alice", "uid": uid,
			"creationTimestamp": meta.Now().Add(-age).UTC().Format(time.RFC3339),
			"labels":            map[string]any{managedLabel: managedValue, kindLabel: api.KindWorkflow, groupLabel: "lab"},
			"annotations":       annotations},
		"spec": map[string]any{"suspend": true},
	}}
	if deleting {
		obj.SetDeletionTimestamp(&meta.Time{Time: time.Now()})
	}
	return obj
}

// The sweep deletes only an old, suspended, marked Workflow, records it Failed with the
// reason and an event, and the informer's later Deleted write keeps that record.
func TestWorkflowSubmissionSweep(t *testing.T) {
	cfg, err := config.Load("../../configs/server.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(t.Context(), "sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	alice, err := db.UpsertIdentity(t.Context(), api.UserInfo{Issuer: "test", Subject: "alice", Username: "alice"}, true, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.CreateGroup(t.Context(), api.CreateGroupRequest{DisplayName: "lab"}, "admin"); err != nil {
		t.Fatal(err)
	}
	if err := db.SetGroupMember(t.Context(), api.UserInfo{Role: "admin"}, "lab", alice.ID, "member"); err != nil {
		t.Fatal(err)
	}
	stuck := sweepWorkflow("stuck", "wf-stuck", 15*time.Minute, true, false)
	fresh := sweepWorkflow("fresh", "wf-fresh", time.Minute, true, false)
	parked := sweepWorkflow("parked", "wf-parked", 15*time.Minute, false, false) // Kueue-suspended: no marker
	deleting := sweepWorkflow("deleting", "wf-deleting", 15*time.Minute, true, true)
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		Workflows: "WorkflowList",
	}, stuck, fresh, parked, deleting)
	services := New(fake.NewSimpleClientset(), dyn, cfg)
	// Only the history fields the sweep writes through: the informer workers are not part of
	// this test, and a persist failure would go through the fallback queue.
	services.WorkflowService.historyStore = db
	services.WorkflowService.enqueueHistory = func(api.JobRecord) {}
	if err := services.WorkflowService.sweepInterruptedSubmissions(t.Context()); err != nil {
		t.Fatal(err)
	}

	after := func(name string) *unstructured.Unstructured {
		t.Helper()
		obj, err := dyn.Resource(Workflows).Namespace("u-alice").Get(t.Context(), name, meta.GetOptions{})
		if err != nil {
			return nil
		}
		return obj
	}
	if after("stuck") != nil {
		t.Fatal("the interrupted submission survived the sweep")
	}
	for _, kept := range []string{"fresh", "parked", "deleting"} {
		if after(kept) == nil {
			t.Fatalf("%s should not have been swept", kept)
		}
	}
	records, err := db.JobHistory(t.Context(), alice.ID, "lab", "wf-stuck")
	if err != nil || len(records) != 1 || records[0].Status != "Failed" || !records[0].Terminal || records[0].Reason != "SubmissionInterrupted" {
		t.Fatalf("history = %+v, %v", records, err)
	}
	// The informer's deletion observation lands after the sweep: the Failed record survives it.
	services.WorkflowService.recordJob(t.Context(), stuck, true)
	records, err = db.JobHistory(t.Context(), alice.ID, "lab", "wf-stuck")
	if err != nil || len(records) != 1 || records[0].Status != "Failed" || records[0].Status == "Deleted" {
		t.Fatalf("history after the Deleted write = %+v, %v", records, err)
	}
	events, err := db.Events(t.Context(), alice.ID, 0, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 || events[0].Kind != "workflow.failed" || events[0].ResourceName != "stuck" {
		t.Fatalf("events = %+v, want the interrupted submission event", events)
	}
}

// A cluster without the Workflow resource has nothing to sweep: the first list without the
// kind warns once and no further attempt is made inside the retry window — no error logs.
func TestWorkflowSubmissionSweepWithoutWorkflowResource(t *testing.T) {
	cfg, err := config.Load("../../configs/server.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(t.Context(), "sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	alice, err := db.UpsertIdentity(t.Context(), api.UserInfo{Issuer: "test", Subject: "alice", Username: "alice"}, true, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.CreateGroup(t.Context(), api.CreateGroupRequest{DisplayName: "lab"}, "admin"); err != nil {
		t.Fatal(err)
	}
	if err := db.SetGroupMember(t.Context(), api.UserInfo{Role: "admin"}, "lab", alice.ID, "member"); err != nil {
		t.Fatal(err)
	}
	// The Workflow resource does not exist on the cluster (Argo Workflows not installed): the
	// list answers the API server's not-found for the resource. A dynamicfake without the list
	// kind would panic instead of answering.
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		Workflows: "WorkflowList",
	})
	dyn.PrependReactor("list", "workflows", func(action ktesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewNotFound(Workflows.GroupResource(), "")
	})
	services := New(fake.NewSimpleClientset(), dyn, cfg)
	services.WorkflowService.historyStore = db
	services.WorkflowService.enqueueHistory = func(api.JobRecord) {}

	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })

	if err := services.WorkflowService.sweepInterruptedSubmissions(t.Context()); err != nil {
		t.Fatalf("first sweep: %v", err)
	}
	if err := services.WorkflowService.sweepInterruptedSubmissions(t.Context()); err != nil {
		t.Fatalf("second sweep inside the retry window: %v", err)
	}

	// No repeated attempts: the second sweep returned early, so only one list ran.
	lists := 0
	for _, action := range dyn.Actions() {
		if action.GetVerb() == "list" && action.GetResource().Resource == "workflows" {
			lists++
		}
	}
	if lists != 1 {
		t.Fatalf("list actions = %d, want exactly one", lists)
	}

	// Any other list error keeps today's behaviour: the sweep returns it for the worker to log.
	dyn.PrependReactor("list", "workflows", func(action ktesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewServiceUnavailable("apiserver down")
	})
	// Outside the retry window the sweep lists again and surfaces the other error.
	services.WorkflowService.sweepNoResource.Store(0)
	if err := services.WorkflowService.sweepInterruptedSubmissions(t.Context()); err == nil {
		t.Fatal("an other list error was swallowed")
	}

	warnings := 0
	for _, line := range strings.Split(strings.TrimSpace(logs.String()), "\n") {
		if line != "" {
			warnings++
			if !strings.Contains(line, "no Workflow resource") {
				t.Fatalf("unexpected log line: %s", line)
			}
		}
	}
	if warnings != 1 {
		t.Fatalf("warnings = %d, want exactly one", warnings)
	}
}
