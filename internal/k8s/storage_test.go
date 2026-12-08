package k8s

import (
	"strings"
	"testing"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	apps "k8s.io/api/apps/v1"
	core "k8s.io/api/core/v1"
	apie "k8s.io/apimachinery/pkg/api/errors"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/utils/ptr"
)

func TestUserVolumeQuotaAndSuspendedDevPodDeletion(t *testing.T) {
	const ns = "u-alice"
	cfg := &config.Config{Tenant: config.Tenant{MaxStorage: "2Gi", MaxVolumes: ptr.To(2),
		StorageClasses: []config.StorageClass{{Name: "local-path", Default: true, AccessModes: []string{"ReadWriteOnce"}}}}}
	client := fake.NewSimpleClientset(&apps.Deployment{
		ObjectMeta: meta.ObjectMeta{Name: "sleeping", Namespace: ns, Labels: devSelector},
		Spec: apps.DeploymentSpec{Replicas: ptr.To(int32(0)), Template: core.PodTemplateSpec{Spec: core.PodSpec{
			Volumes: []core.Volume{{Name: "disk", VolumeSource: core.VolumeSource{PersistentVolumeClaim: &core.PersistentVolumeClaimVolumeSource{ClaimName: "cache"}}}},
		}}},
	})
	m := New(client, nil, cfg)
	if err := m.Observer.ConfigureWorkloadCache(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Storage.CreateVolume(t.Context(), ns, api.CreateVolumeRequest{Name: "cache", Size: "2Gi"}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Storage.CreateVolume(t.Context(), ns, api.CreateVolumeRequest{Name: "extra", Size: "1Gi"}); err == nil || !strings.Contains(err.Error(), "QUOTA_EXCEEDED") {
		t.Fatalf("quota error = %v", err)
	}
	// A stopped DevPod no longer blocks the deletion: the volume leaves its spec first, so the
	// next start does not remount a claim that is gone.
	if err := m.Storage.DeleteVolume(t.Context(), ns, "cache"); err != nil {
		t.Fatalf("deletion error = %v", err)
	}
	d, err := client.AppsV1().Deployments(ns).Get(t.Context(), "sleeping", meta.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Spec.Template.Spec.Volumes) != 0 {
		t.Fatalf("the stopped DevPod still mounts the deleted volume: %v", d.Spec.Template.Spec.Volumes)
	}
	if _, err := client.CoreV1().PersistentVolumeClaims(ns).Get(t.Context(), "cache", meta.GetOptions{}); !apie.IsNotFound(err) {
		t.Fatalf("the volume survived its deletion: %v", err)
	}
}

func TestVolumeInfoResizeStatusNeedsTrueConditions(t *testing.T) {
	resizing := func(status core.ConditionStatus) core.PersistentVolumeClaimCondition {
		return core.PersistentVolumeClaimCondition{Type: core.PersistentVolumeClaimResizing, Status: status}
	}
	for _, tc := range []struct {
		conditions []core.PersistentVolumeClaimCondition
		want       string
	}{
		{nil, "none"},
		{[]core.PersistentVolumeClaimCondition{resizing(core.ConditionTrue)}, "resizing"},
		// A finished or failed resize leaves its Resizing entry behind: only a True
		// condition says the claim is still growing.
		{[]core.PersistentVolumeClaimCondition{resizing(core.ConditionFalse)}, "none"},
		{[]core.PersistentVolumeClaimCondition{resizing(core.ConditionUnknown)}, "none"},
		{[]core.PersistentVolumeClaimCondition{{Type: core.PersistentVolumeClaimFileSystemResizePending, Status: core.ConditionTrue}}, "filesystem_resize_pending"},
		{[]core.PersistentVolumeClaimCondition{resizing(core.ConditionFalse), {Type: core.PersistentVolumeClaimFileSystemResizePending, Status: core.ConditionTrue}}, "filesystem_resize_pending"},
	} {
		info := volumeInfo(&core.PersistentVolumeClaim{ObjectMeta: meta.ObjectMeta{Name: "data"}, Status: core.PersistentVolumeClaimStatus{Phase: core.ClaimBound, Conditions: tc.conditions}})
		if info.ResizeStatus != tc.want {
			t.Fatalf("conditions %v: resize_status = %q, want %q", tc.conditions, info.ResizeStatus, tc.want)
		}
	}
}

func TestVolumeUsesMarksStoppedDevPods(t *testing.T) {
	const ns = "u-alice"
	mount := core.Volume{Name: "disk", VolumeSource: core.VolumeSource{
		PersistentVolumeClaim: &core.PersistentVolumeClaimVolumeSource{ClaimName: "cache"}}}
	deployment := func(name string) *apps.Deployment {
		return &apps.Deployment{ObjectMeta: meta.ObjectMeta{Name: name, Namespace: ns, Labels: devSelector},
			Spec: apps.DeploymentSpec{Replicas: ptr.To(int32(0)), Template: core.PodTemplateSpec{
				Spec: core.PodSpec{Volumes: []core.Volume{mount}}}}}
	}
	manual, deleted, live := deployment("manual"), deployment("gone"), deployment("live")
	setDevStopReason(manual, stopManual)
	setDevStopReason(deleted, stopDeleted)
	live.Spec.Replicas = ptr.To(int32(1))
	terminating := deployment("terminating")
	terminating.DeletionTimestamp = ptr.To(meta.Now())
	client := fake.NewSimpleClientset(manual, deleted, live, terminating)
	m := New(client, nil, &config.Config{})
	uses, err := m.Storage.volumeUses(t.Context(), ns)
	if err != nil {
		t.Fatal(err)
	}
	ref := func(name string) api.VolumeUse {
		for _, use := range uses["cache"] {
			if use.Name == name {
				return use
			}
		}
		return api.VolumeUse{}
	}
	// Every stopped Deployment is a hint that no longer blocks a deletion: a manual stop, the
	// reaper's committed idle deletion, and one still terminating.
	for _, name := range []string{"manual", "gone", "terminating"} {
		if !ref(name).Stopped {
			t.Fatalf("%s is not marked stopped: %+v", name, ref(name))
		}
	}
	if ref("live").Stopped {
		t.Fatal("the running DevPod is marked stopped")
	}
}

func TestUserVolumeQuotaDoesNotChangeRequestedSize(t *testing.T) {
	cfg := &config.Config{Tenant: config.Tenant{MaxStorage: "5Gi",
		StorageClasses: []config.StorageClass{{Name: "local-path", Default: true, AccessModes: []string{"ReadWriteOnce"}, AllowExpansion: true}}}}
	m := New(fake.NewSimpleClientset(), nil, cfg)
	ctx := t.Context()
	if _, err := m.Storage.CreateVolume(ctx, "u-alice", api.CreateVolumeRequest{Name: "first", Size: "2Gi"}); err != nil {
		t.Fatal(err)
	}
	v, err := m.Storage.CreateVolume(ctx, "u-alice", api.CreateVolumeRequest{Name: "second", Size: "1Gi"})
	if err != nil || v.Size != "1Gi" {
		t.Fatalf("creation = %v, %v", v, err)
	}
	v, err = m.Storage.ResizeVolume(ctx, "u-alice", "second", api.ResizeVolumeRequest{Size: "3Gi"})
	if err != nil || v.Size != "3Gi" {
		t.Fatalf("resize = %v, %v", v, err)
	}
}

func TestWorkloadStorageRejectsSingleWriterClaimsForMultipleReplicas(t *testing.T) {
	const ns = "u-alice"
	cfg := &config.Config{Tenant: config.Tenant{Workspace: config.Workspace{Name: "workspace-pvc", AccessMode: "ReadWriteOnce"}}}
	client := fake.NewSimpleClientset(&core.PersistentVolumeClaim{
		ObjectMeta: meta.ObjectMeta{Name: "workspace-pvc", Namespace: ns},
		Spec:       core.PersistentVolumeClaimSpec{AccessModes: []core.PersistentVolumeAccessMode{core.ReadWriteOnce}},
	}, &core.PersistentVolumeClaim{
		ObjectMeta: meta.ObjectMeta{Name: "cache", Namespace: ns, Labels: map[string]string{"hephaestus.dev/managed-by": "user-volume"}},
		Spec:       core.PersistentVolumeClaimSpec{AccessModes: []core.PersistentVolumeAccessMode{core.ReadWriteOncePod}},
	})
	m := New(client, nil, cfg)
	f := api.FlavorInfo{Memory: "4Gi"}
	pod := core.PodSpec{Containers: []core.Container{{Name: "main"}}}
	if err := m.Storage.applyStorage(t.Context(), m.Jobs.cfg.Server, ns, api.WorkloadStorage{}, f, true, &pod, nil); err == nil || !strings.Contains(err.Error(), "mount_workspace") {
		t.Fatalf("workspace error = %v", err)
	}
	opts := api.WorkloadStorage{MountWorkspace: ptr.To(false), Mounts: []api.MountSpec{{Type: "vol", Name: "cache", MountPath: "/cache"}}}
	if err := m.Storage.applyStorage(t.Context(), m.Jobs.cfg.Server, ns, opts, f, true, &pod, nil); err == nil || !strings.Contains(err.Error(), "ReadWriteMany") {
		t.Fatalf("user volume error = %v", err)
	}
	opts.Mounts, opts.SHMSize, opts.ScratchSize = nil, "1Gi", "2Gi"
	if err := m.Storage.applyStorage(t.Context(), m.Jobs.cfg.Server, ns, opts, f, true, &pod, nil); err != nil {
		t.Fatal(err)
	}
	if len(pod.Volumes) != 2 || pod.Volumes[0].EmptyDir.Medium != core.StorageMediumMemory ||
		pod.Volumes[0].EmptyDir.SizeLimit.String() != "1Gi" || pod.Volumes[1].EmptyDir.SizeLimit.String() != "2Gi" {
		t.Fatalf("volumes = %+v", pod.Volumes)
	}
}
