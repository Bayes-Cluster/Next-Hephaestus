package k8s

import (
	"testing"
	"time"

	"context"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	core "k8s.io/api/core/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/tools/cache"
)

func TestWorkloadCachePodReads(t *testing.T) {
	running := &core.Pod{
		ObjectMeta: meta.ObjectMeta{Name: "running", Namespace: "test", ManagedFields: []meta.ManagedFieldsEntry{{Manager: "test"}}},
		Status:     core.PodStatus{Phase: core.PodRunning},
	}
	finished := running.DeepCopy()
	finished.Name = "finished"
	finished.Status.Phase = core.PodSucceeded
	manager := New(fake.NewSimpleClientset(running, finished), nil, &config.Config{})
	observer := manager.Observer
	if err := observer.ConfigureWorkloadCache(t.Context()); err != nil {
		t.Fatal(err)
	}
	pods, err := observer.listPods(t.Context(), "test", meta.ListOptions{})
	if err != nil || len(pods.Items) != 2 {
		t.Fatalf("cold list: %v, %v", pods, err)
	}
	observer.StartWorkloadCache(t.Context())
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if !cache.WaitForCacheSync(ctx.Done(), observer.workloadCache.pods.HasSynced) {
		t.Fatal("pod cache did not sync")
	}
	pods, err = observer.listPods(ctx, "", meta.ListOptions{FieldSelector: "status.phase=Running"})
	if err != nil || len(pods.Items) != 1 || pods.Items[0].Name != running.Name {
		t.Fatalf("filtered list: %v, %v", pods, err)
	}
	if len(pods.Items[0].ManagedFields) != 0 {
		t.Fatal("cached pod retained managedFields")
	}
}
