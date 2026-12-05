package tenant

import (
	"context"
	"testing"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	core "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
	"k8s.io/utils/ptr"
)

func TestEnsureArtifactAliasAfterSourceExpansionSecretAdded(t *testing.T) {
	ctx := t.Context()
	backing := &core.PersistentVolume{ObjectMeta: metav1.ObjectMeta{Name: "backing"}, Spec: core.PersistentVolumeSpec{
		PersistentVolumeSource: core.PersistentVolumeSource{CSI: &core.CSIPersistentVolumeSource{Driver: "csi.example", VolumeHandle: "public"}},
	}}
	source := &core.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Name: PublicArtifacts, Namespace: ArtifactNamespace},
		Spec:   core.PersistentVolumeClaimSpec{VolumeName: backing.Name, AccessModes: []core.PersistentVolumeAccessMode{core.ReadWriteMany}},
		Status: core.PersistentVolumeClaimStatus{Phase: core.ClaimBound}}
	client := fake.NewSimpleClientset(backing, source)
	r := New(client, nil, &config.Config{})
	size := resource.MustParse(publicPoolSize)
	if _, err := r.EnsureArtifactAlias(ctx, ArtifactNamespace, PublicArtifacts, "u-alice", PublicArtifactsRO, size); err != nil {
		t.Fatal(err)
	}
	backing.Spec.CSI.ControllerExpandSecretRef = &core.SecretReference{Name: "expansion", Namespace: "kube-system"}
	if _, err := client.CoreV1().PersistentVolumes().Update(ctx, backing, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	for _, namespace := range []string{"u-alice", "u-bob"} {
		if _, err := r.EnsureArtifactAlias(ctx, ArtifactNamespace, PublicArtifacts, namespace, PublicArtifactsRO, size); err != nil {
			t.Fatalf("%s: %v", namespace, err)
		}
		alias, err := client.CoreV1().PersistentVolumes().Get(ctx, staticVolumeName(namespace, PublicArtifactsRO), metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if !alias.Spec.CSI.ReadOnly || alias.Spec.CSI.ControllerExpandSecretRef != nil {
			t.Errorf("%s: expected a read-only alias without expansion credentials", namespace)
		}
	}
}

func TestEnsureTenantPreservesBoundWorkspaceSpecAndReservesStorage(t *testing.T) {
	client := fake.NewSimpleClientset(&core.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{Name: "workspace-pvc", Namespace: "u-alice"},
		Spec: core.PersistentVolumeClaimSpec{VolumeName: "existing-pv", AccessModes: []core.PersistentVolumeAccessMode{core.ReadWriteOnce},
			Resources: core.VolumeResourceRequirements{Requests: core.ResourceList{core.ResourceStorage: resource.MustParse("25Gi")}}},
		Status: core.PersistentVolumeClaimStatus{Phase: core.ClaimBound},
	})
	cfg := &config.Config{Tenant: config.Tenant{DefaultClusterQueue: "cpu", KueueAPIVersion: "kueue.x-k8s.io/v1beta2",
		Workspace: config.Workspace{Name: "workspace-pvc", StorageClass: "new-class", Size: "20Gi", AccessMode: "ReadWriteMany"}}}
	r := New(client, dynamicfake.NewSimpleDynamicClient(runtime.NewScheme()), cfg)
	if _, err := r.EnsureTenant(t.Context(), "alice", nil, r.EnsureGroupQueue); err != nil {
		t.Fatal(err)
	}
	claim, err := client.CoreV1().PersistentVolumeClaims("u-alice").Get(t.Context(), "workspace-pvc", metav1.GetOptions{})
	if err != nil || claim.Spec.VolumeName != "existing-pv" || claim.Spec.StorageClassName != nil || claim.Spec.AccessModes[0] != core.ReadWriteOnce {
		t.Fatalf("bound workspace = %v, %v", claim, err)
	}
	quotas, err := client.CoreV1().ResourceQuotas("u-alice").List(t.Context(), metav1.ListOptions{})
	if err != nil || len(quotas.Items) != 1 {
		t.Fatalf("quotas = %v, %v", quotas, err)
	}
	hard := quotas.Items[0].Spec.Hard
	size, count := hard[core.ResourceRequestsStorage], hard[core.ResourcePersistentVolumeClaims]
	if size.String() != "225Gi" || count.Value() != 11 {
		t.Fatalf("quota = %v", hard)
	}
}

func TestEnsureTenantIdempotent(t *testing.T) {
	ctx := context.Background()
	client := fake.NewSimpleClientset()
	dynamic := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme())
	cfg := &config.Config{
		Tenant: config.Tenant{NamespacePrefix: "u-", DefaultClusterQueue: "cpu", KueueAPIVersion: "kueue.x-k8s.io/v1beta2",
			Workspace: config.Workspace{Name: "workspace-pvc", StorageClass: "shared", Size: "20Gi", AccessMode: "ReadWriteMany",
				CSI: &config.StaticCSI{Driver: "csi.storage.example", MountOptions: []string{"subdir=/users/{namespace}"}}}},
		Datasets: []config.Dataset{
			{DatasetInfo: api.DatasetInfo{Name: "demo"}, PVCName: "dataset-demo", CSI: &config.StaticCSI{Driver: "csi.storage.example", MountOptions: []string{"subdir=/datasets/demo"}}, AllowedGroups: []string{"research"}},
			{DatasetInfo: api.DatasetInfo{Name: "private"}, PVCName: "dataset-private", StorageClass: "shared", AllowedGroups: []string{"other"}},
			{DatasetInfo: api.DatasetInfo{Name: "open"}, PVCName: "dataset-open", StorageClass: "shared", AllowedGroups: []string{"*"}},
		},
	}
	r := New(client, dynamic, cfg)
	groups := []api.Group{{ID: "research"}}
	for i := 0; i < 2; i++ {
		ns, err := r.EnsureTenant(ctx, "alice", groups, r.EnsureGroupQueue)
		if ns != "u-alice" || err != nil {
			t.Fatalf("EnsureTenant = %q, %v", ns, err)
		}
	}
	ns, err := client.CoreV1().Namespaces().Get(ctx, "u-alice", metav1.GetOptions{})
	if err != nil || ns.Labels["next-hephaestus.io/tenant"] != "alice" {
		t.Fatalf("namespace = %+v, %v", ns, err)
	}
	list, err := client.CoreV1().PersistentVolumeClaims("u-alice").List(ctx, metav1.ListOptions{})
	if err != nil || len(list.Items) != 3 {
		t.Fatalf("claims = %+v, %v", list, err)
	}
	for _, claim := range list.Items {
		if claim.Name == "dataset-private" {
			t.Fatal("mounted a dataset outside the tenant's groups")
		}
		if claim.Spec.VolumeName == "" {
			continue
		}
		pv, err := client.CoreV1().PersistentVolumes().Get(ctx, claim.Spec.VolumeName, metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if claim.Name == "workspace-pvc" && pv.Spec.MountOptions[0] != "subdir=/users/u-alice" {
			t.Errorf("workspace mount: %v", pv.Spec.MountOptions)
		}
		if claim.Name == "dataset-demo" && (!pv.Spec.CSI.ReadOnly || claim.Spec.AccessModes[0] != "ReadOnlyMany" || pv.Spec.MountOptions[0] != "subdir=/datasets/demo") {
			t.Errorf("unsafe dataset binding: %+v", pv.Spec)
		}
	}
	queues := dynamic.Resource(KueueResource(cfg.Tenant.KueueAPIVersion, "localqueues")).Namespace("u-alice")
	queue, err := queues.Get(ctx, "lq-research", metav1.GetOptions{})
	if err != nil || queue.GetAPIVersion() != "kueue.x-k8s.io/v1beta2" {
		t.Fatalf("LocalQueue = %v, %v", queue, err)
	}
	// Every group adds its own queue and widens the namespace with its datasets.
	groups = append(groups, api.Group{ID: "other", AllowedDatasets: []string{"private"}, DatasetsOverridden: true})
	if _, err := r.EnsureTenant(ctx, "alice", groups, r.EnsureGroupQueue); err != nil {
		t.Fatal(err)
	}
	if list, err = client.CoreV1().PersistentVolumeClaims("u-alice").List(ctx, metav1.ListOptions{}); err != nil || len(list.Items) != 4 {
		t.Fatalf("claims with a second group = %d, %v", len(list.Items), err)
	}
	if _, err := queues.Get(ctx, "lq-other", metav1.GetOptions{}); err != nil {
		t.Fatalf("second group queue: %v", err)
	}
	ns.Labels["next-hephaestus.io/tenant"] = "someone-else"
	if _, err := client.CoreV1().Namespaces().Update(ctx, ns, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.EnsureTenant(ctx, "alice", nil, r.EnsureGroupQueue); err == nil {
		t.Fatal("accepted mismatched namespace owner")
	}
}

func TestEnsureClaimEmptyClassSelectsClusterDefault(t *testing.T) {
	ctx := context.Background()
	client := fake.NewSimpleClientset()
	r := New(client, dynamicfake.NewSimpleDynamicClient(runtime.NewScheme()), &config.Config{})
	if err := r.ensureClaim(ctx, "u-alice", "workspace-pvc", "", "20Gi", core.ReadWriteOnce, nil, nil); err != nil {
		t.Fatal(err)
	}
	claim, err := client.CoreV1().PersistentVolumeClaims("u-alice").Get(ctx, "workspace-pvc", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if claim.Spec.StorageClassName != nil {
		t.Fatalf("empty class must select the cluster default, got %q", *claim.Spec.StorageClassName)
	}
	if err := r.ensureClaim(ctx, "u-alice", "dataset", "fast", "5Gi", core.ReadWriteOnce, nil, nil); err != nil {
		t.Fatal(err)
	}
	named, err := client.CoreV1().PersistentVolumeClaims("u-alice").Get(ctx, "dataset", metav1.GetOptions{})
	if err != nil || named.Spec.StorageClassName == nil || *named.Spec.StorageClassName != "fast" {
		t.Fatalf("named class = %+v, %v", named.Spec, err)
	}
}

func TestEnsureClaimEmptyDynamicClassAcceptsDefaultedClaim(t *testing.T) {
	ctx := context.Background()
	client := fake.NewSimpleClientset()
	const defaultClass = "cluster-default"
	// Emulate the DefaultStorageClass admission plugin: the persisted claim
	// never carries nil, whether or not it has bound yet.
	client.PrependReactor("create", "persistentvolumeclaims", func(action k8stesting.Action) (bool, runtime.Object, error) {
		action.(k8stesting.CreateAction).GetObject().(*core.PersistentVolumeClaim).Spec.StorageClassName = ptr.To(defaultClass)
		return false, nil, nil
	})
	r := New(client, dynamicfake.NewSimpleDynamicClient(runtime.NewScheme()), &config.Config{})
	for i := range 2 {
		if err := r.ensureClaim(ctx, "u-alice", "workspace-pvc", "", "20Gi", core.ReadWriteOnce, nil, nil); err != nil {
			t.Fatalf("reconcile %d: %v", i+1, err)
		}
	}
	claim, err := client.CoreV1().PersistentVolumeClaims("u-alice").Get(ctx, "workspace-pvc", metav1.GetOptions{})
	if err != nil || claim.Spec.StorageClassName == nil || *claim.Spec.StorageClassName != defaultClass {
		t.Fatalf("defaulted claim = %+v, %v", claim.Spec, err)
	}
}

func TestEnsureClaimStaticCSIEmptyClassNamesBothSides(t *testing.T) {
	ctx := context.Background()
	client := fake.NewSimpleClientset()
	r := New(client, dynamicfake.NewSimpleDynamicClient(runtime.NewScheme()), &config.Config{})
	if err := r.ensureClaim(ctx, "u-alice", "workspace-pvc", "", "20Gi", core.ReadWriteOnce,
		&config.StaticCSI{Driver: "csi.storage.example"}, nil); err != nil {
		t.Fatal(err)
	}
	claim, err := client.CoreV1().PersistentVolumeClaims("u-alice").Get(ctx, "workspace-pvc", metav1.GetOptions{})
	if err != nil || claim.Spec.StorageClassName == nil || *claim.Spec.StorageClassName != "" {
		t.Fatalf("static claim class = %v, %v", claim.Spec.StorageClassName, err)
	}
	if claim.Spec.VolumeName == "" {
		t.Fatal("static claim pre-bound to no volume")
	}
	pv, err := client.CoreV1().PersistentVolumes().Get(ctx, claim.Spec.VolumeName, metav1.GetOptions{})
	if err != nil || pv.Spec.StorageClassName != "" {
		t.Fatalf("static volume class = %q, %v", pv.Spec.StorageClassName, err)
	}
}
