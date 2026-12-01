package k8s

import (
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/billing"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/store"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	core "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/utils/ptr"
)

func TestDevPodResizePreservesLaunchSettings(t *testing.T) {
	cfg, err := config.Load("../../configs/server.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Images[0].DevPodCommand = []string{"service", "--foreground"}
	client := fake.NewSimpleClientset()
	m := New(client, nil, cfg)
	ctx := t.Context()
	const ns = "u-alice"
	_, err = m.DevPods.CreateDevPod(ctx, ns, nil, api.CreateDevPodRequest{
		Name: "studio", Flavor: "cpu-small", Image: cfg.Images[0].Name, Ports: []int{8888},
	})
	if err != nil {
		t.Fatal(err)
	}
	deployments := client.AppsV1().Deployments(ns)
	before, err := deployments.Get(ctx, "studio", meta.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	pod := &before.Spec.Template.Spec
	pod.Volumes = append(pod.Volumes, core.Volume{Name: "user-data", VolumeSource: core.VolumeSource{
		PersistentVolumeClaim: &core.PersistentVolumeClaimVolumeSource{ClaimName: "user-data-pvc"},
	}})
	pod.Containers[0].VolumeMounts = append(pod.Containers[0].VolumeMounts, core.VolumeMount{Name: "user-data", MountPath: "/data"})
	pod.Containers[0].EnvFrom = []core.EnvFromSource{{SecretRef: &core.SecretEnvSource{
		LocalObjectReference: core.LocalObjectReference{Name: "secret-model-key"},
	}}}
	if _, err := deployments.Update(ctx, before, meta.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	info, err := m.DevPods.StopDevPod(ctx, ns, "studio")
	if err != nil || info.Status != "Stopped" || info.StopReason != "manual" {
		t.Fatalf("stop = %+v, %v", info, err)
	}
	if _, err := m.DevPods.ResizeDevPod(ctx, ns, "studio", "missing"); err == nil {
		t.Fatal("resize accepted unknown flavor")
	}
	info, err = m.DevPods.ResizeDevPod(ctx, ns, "studio", "cpu-medium")
	if err != nil || info.Flavor != "cpu-medium" || info.StopReason != "manual" {
		t.Fatalf("resize = %+v, %v", info, err)
	}
	after, err := deployments.Get(ctx, "studio", meta.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	actual := &after.Spec.Template.Spec.Containers[0]
	if actual.Resources.Requests.Cpu().Cmp(resource.MustParse("4")) != 0 || ptr.Deref(after.Spec.Replicas, 1) != 0 {
		t.Fatalf("resize left requests %v and replicas %v", actual.Resources.Requests, after.Spec.Replicas)
	}
	expected := pod.Containers[0].DeepCopy()
	expected.Resources = actual.Resources
	if !reflect.DeepEqual(actual, expected) || !reflect.DeepEqual(after.Spec.Template.Spec.Volumes, pod.Volumes) {
		t.Fatalf("resize changed launch settings: container = %+v, volumes = %+v", actual, after.Spec.Template.Spec.Volumes)
	}
}

func TestBillingTickReleasesDevPodToManualAfterTopUp(t *testing.T) {
	cfg, err := config.Load("../../configs/server.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Billing.Mode = "prepaid"
	cfg.Billing.GracePeriodMinutes = 0
	ctx := t.Context()
	db, err := store.Open(ctx, "sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	u, err := db.UpsertIdentity(ctx, api.UserInfo{Issuer: "test", Subject: "alice", Username: "alice"}, true, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	client := fake.NewSimpleClientset()
	m := New(client, nil, cfg)
	if _, err := m.DevPods.CreateDevPod(ctx, u.Namespace, nil, api.CreateDevPodRequest{Name: "studio", Flavor: "cpu-small", Image: "pytorch-cpu"}); err != nil {
		t.Fatal(err)
	}
	engine := billing.Engine{Store: db, Source: m.Observer, Config: cfg}
	if _, err := db.Credit(ctx, u.ID, "adjustment", -10, "", "test"); err != nil {
		t.Fatal(err)
	}
	check := func(want string) {
		t.Helper()
		if err := engine.Tick(ctx, time.Now()); err != nil {
			t.Fatal(err)
		}
		d, err := client.AppsV1().Deployments(u.Namespace).Get(ctx, "studio", meta.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if ptr.Deref(d.Spec.Replicas, -1) != 0 || d.Annotations["next-hephaestus.io/stop-reason"] != want {
			t.Fatalf("billing tick left replicas %v and reason %q, want zero and %q", d.Spec.Replicas, d.Annotations[stopReason], want)
		}
	}
	check("billing_hold")
	if out, err := m.DevPods.StopDevPod(ctx, u.Namespace, "studio"); err != nil || out.StopReason != "billing_hold" {
		t.Fatalf("stop removed hold: %+v, %v", out, err)
	}
	if _, err := db.Credit(ctx, u.ID, "adjustment", 5, "", "test"); err != nil {
		t.Fatal(err)
	}
	check("billing_hold")
	if _, err := db.Credit(ctx, u.ID, "adjustment", 5, "", "test"); err != nil {
		t.Fatal(err)
	}
	check("manual")
	_, _, err = m.DevPods.OpenDevPod(ctx, u.Namespace, "studio", 0)
	var detail api.Error
	if !errors.As(err, &detail) || detail.Code != "DEV_POD_STOPPED" {
		t.Fatalf("auto-wake after recovery = %v", err)
	}
	if out, err := m.DevPods.StartDevPod(ctx, u.Namespace, "studio"); err != nil || out.StopReason != "" {
		t.Fatalf("start after recovery = %+v, %v", out, err)
	}
}
