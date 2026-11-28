package tenant

import (
	"context"
	"testing"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
)

func TestEnsureTenantIdempotent(t *testing.T) {
	ctx := context.Background()
	client := fake.NewSimpleClientset()
	dynamic := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme())
	cfg := &config.Config{
		Tenant: config.Tenant{NamespacePrefix: "u-", DefaultLocalQueue: "default", DefaultClusterQueue: "cpu", KueueAPIVersion: "kueue.x-k8s.io/v1beta2",
			Workspace: config.Workspace{Name: "workspace-pvc", StorageClass: "juicefs", Size: "20Gi", AccessMode: "ReadWriteMany"},
			JuiceFS:   &config.JuiceFS{SecretName: "juicefs", SecretNamespace: "storage", WorkspaceStatic: true}},
		Datasets: []config.Dataset{
			{DatasetInfo: api.DatasetInfo{Name: "demo"}, PVCName: "dataset-demo", JuiceFSSubdir: "/datasets/demo", AllowedGroups: []string{"research"}},
			{DatasetInfo: api.DatasetInfo{Name: "private"}, PVCName: "dataset-private", JuiceFSSubdir: "/datasets/private", AllowedGroups: []string{"other"}},
		},
	}
	r := New(client, dynamic, cfg)
	for i := 0; i < 2; i++ {
		ns, err := r.EnsureTenant(ctx, "alice", []string{"research"})
		if ns != "u-alice" || err != nil {
			t.Fatalf("EnsureTenant = %q, %v", ns, err)
		}
	}
	ns, err := client.CoreV1().Namespaces().Get(ctx, "u-alice", metav1.GetOptions{})
	if err != nil || ns.Labels["next-hephaestus.io/tenant"] != "alice" {
		t.Fatalf("namespace = %+v, %v", ns, err)
	}
	list, err := client.CoreV1().PersistentVolumeClaims("u-alice").List(ctx, metav1.ListOptions{})
	if err != nil || len(list.Items) != 2 {
		t.Fatalf("claims = %+v, %v", list, err)
	}
	for _, claim := range list.Items {
		pv, err := client.CoreV1().PersistentVolumes().Get(ctx, claim.Spec.VolumeName, metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if claim.Name == "workspace-pvc" && pv.Spec.MountOptions[0] != "subdir=/users/alice" {
			t.Errorf("workspace mount: %v", pv.Spec.MountOptions)
		}
		if claim.Name == "dataset-demo" && (!pv.Spec.CSI.ReadOnly || claim.Spec.AccessModes[0] != "ReadOnlyMany" || pv.Spec.MountOptions[0] != "subdir=/datasets/demo") {
			t.Errorf("unsafe dataset binding: %+v", pv.Spec)
		}
	}
	queue, err := dynamic.Resource(KueueResource(cfg.Tenant.KueueAPIVersion, "localqueues")).Namespace("u-alice").Get(ctx, "default", metav1.GetOptions{})
	if err != nil || queue.GetAPIVersion() != "kueue.x-k8s.io/v1beta2" {
		t.Fatalf("LocalQueue = %v, %v", queue, err)
	}
	ns.Labels["next-hephaestus.io/tenant"] = "someone-else"
	if _, err := client.CoreV1().Namespaces().Update(ctx, ns, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.EnsureTenant(ctx, "alice", nil); err == nil {
		t.Fatal("accepted mismatched namespace owner")
	}
}
