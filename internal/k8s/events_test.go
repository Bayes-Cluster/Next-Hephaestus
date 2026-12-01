package k8s

import (
	"context"
	"testing"
	"time"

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

func TestTerminalEventsInformer(t *testing.T) {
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
		map[schema.GroupVersionResource]string{JobSets: "JobSetList", Workflows: "WorkflowList", {Group: "kueue.x-k8s.io", Version: "v1beta1", Resource: "workloads"}: "WorkloadList"}, set, workflow)
	start := func() func() {
		t.Helper()
		cfg := &config.Config{}
		cfg.Tenant.KueueAPIVersion = "kueue.x-k8s.io/v1beta1"
		manager := New(client, dyn, cfg)
		manager.dataStore = db
		if err := manager.ConfigureWorkloadCache(ctx); err != nil {
			t.Fatal(err)
		}
		runCtx, cancel := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() {
			defer close(done)
			manager.RunPlatformEvents(runCtx)
		}()
		return func() {
			cancel()
			<-done
		}
	}
	waitForEvents := func(count int) []api.PlatformEvent {
		t.Helper()
		deadline := time.Now().Add(3 * time.Second)
		for {
			events, err := db.Events(ctx, u.ID, 0, 10)
			if err != nil {
				t.Fatal(err)
			}
			if len(events) == count {
				return events
			}
			if time.Now().After(deadline) {
				t.Fatalf("got %v, want %d events", events, count)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	stop := start()
	waitForEvents(3)
	stop()
	stop = start()
	defer stop()
	var errDelete = client.BatchV1().Jobs(u.Namespace).Delete(ctx, "training", meta.DeleteOptions{})
	if errDelete != nil {
		t.Fatal(errDelete)
	}
	if _, err := client.BatchV1().Jobs(u.Namespace).Create(ctx, job("replacement"), meta.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	counts := map[string]int{}
	for _, event := range waitForEvents(4) {
		counts[event.Kind]++
	}
	if counts["job.succeeded"] != 2 || counts["job.failed"] != 1 || counts["workflow.failed"] != 1 {
		t.Fatalf("unexpected event counts: %v", counts)
	}
}
