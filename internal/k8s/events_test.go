package k8s

import (
	"testing"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/store"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	batch "k8s.io/api/batch/v1"
	core "k8s.io/api/core/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
)

func TestTerminalEventsDeduplicateAcrossScans(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(ctx, "sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	u, err := db.UpsertIdentity(ctx, api.UserInfo{Issuer: "issuer", Subject: "alice", Username: "alice"}, true, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	labels := map[string]string{queueLabel: "default", flavorLabel: "small", managedLabel: managedValue}
	job := func(uid types.UID) *batch.Job {
		return &batch.Job{
			ObjectMeta: meta.ObjectMeta{Name: "training", Namespace: u.Namespace, UID: uid, Labels: labels},
			Status:     batch.JobStatus{Conditions: []batch.JobCondition{{Type: batch.JobComplete, Status: core.ConditionTrue}}},
		}
	}
	object := func(name, kind, version string, status map[string]any) *unstructured.Unstructured {
		o := &unstructured.Unstructured{Object: map[string]any{"apiVersion": version, "kind": kind, "status": status}}
		o.SetName(name)
		o.SetNamespace(u.Namespace)
		o.SetUID(types.UID(name))
		o.SetLabels(labels)
		return o
	}
	set := object("set", "JobSet", "jobset.x-k8s.io/v1alpha2", map[string]any{
		"conditions": []any{map[string]any{"type": "Failed", "status": "True"}},
	})
	workflow := object("workflow", "Workflow", workflowVersion, map[string]any{"phase": "Error"})
	client := fake.NewSimpleClientset(job("original"))
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
		map[schema.GroupVersionResource]string{JobSets: "JobSetList", Workflows: "WorkflowList"}, set, workflow)
	scan := func() {
		t.Helper()
		manager := New(client, dyn, &config.Config{})
		manager.Jobs.dataStore = db
		if err := manager.Observer.scanTerminalEvents(ctx); err != nil {
			t.Fatal(err)
		}
	}
	scan()
	scan()
	var errDelete = client.BatchV1().Jobs(u.Namespace).Delete(ctx, "training", meta.DeleteOptions{})
	if errDelete != nil {
		t.Fatal(errDelete)
	}
	if _, err := client.BatchV1().Jobs(u.Namespace).Create(ctx, job("replacement"), meta.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	scan()
	events, err := db.Events(ctx, u.ID, 0, 10)
	if err != nil || len(events) != 4 {
		t.Fatalf("terminal events = %v, %v", events, err)
	}
	for i, kind := range []string{"job.succeeded", "job.failed", "workflow.failed", "job.succeeded"} {
		if events[i].Kind != kind {
			t.Fatalf("event %d = %s, want %s", i, events[i].Kind, kind)
		}
	}
}
