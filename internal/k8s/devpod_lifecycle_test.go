package k8s

import (
	"database/sql"
	"errors"
	"maps"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/billing"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/store"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	apps "k8s.io/api/apps/v1"
	core "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/utils/ptr"
)

func TestRuntimeMinutesOff(t *testing.T) {
	settings := config.Server{DevPodMaxRuntimeMinutes: 240, DevPodMaxRuntimeLimitMinutes: 1440}
	if got, err := runtimeMinutes(settings, -1); err != nil || got != -1 {
		t.Fatalf("off = %d, %v", got, err)
	}
	if got, err := runtimeMinutes(settings, 0); err != nil || got != 240 {
		t.Fatalf("platform default = %d, %v", got, err)
	}
	if got, err := runtimeMinutes(settings, 60); err != nil || got != 60 {
		t.Fatalf("explicit limit = %d, %v", got, err)
	}
}

func TestDevPodResizeChecksDiskLimits(t *testing.T) {
	cfg, err := config.Load("../../configs/server.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	// The new flavor hosts at most 8Gi of shared memory; the DevPod carries more, which its
	// current flavor's memory allows.
	for i := range cfg.Flavors {
		switch cfg.Flavors[i].Name {
		case "cpu-small":
			cfg.Flavors[i].Memory = "128Gi"
		case "cpu-medium":
			cfg.Flavors[i].MaxSHMSize = "8Gi"
		}
	}
	client := fake.NewSimpleClientset()
	m := New(client, nil, cfg)
	ctx := t.Context()
	const ns = "u-alice"
	_, err = m.DevPods.CreateDevPod(groupContext(ctx), ns, api.CreateDevPodRequest{
		Name: "studio", Flavor: "cpu-small", Image: cfg.Images[0].Name, WorkloadStorage: api.WorkloadStorage{SHMSize: "64Gi"},
	}, "")
	if err != nil {
		t.Fatal(err)
	}
	before, err := client.AppsV1().Deployments(ns).Get(ctx, "studio", meta.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.DevPods.UpdateDevPod(ctx, ns, "studio", api.UpdateDevPodRequest{Flavor: "cpu-medium"}); err == nil {
		t.Fatal("resize accepted a flavor the shm size exceeds")
	}
	after, err := client.AppsV1().Deployments(ns).Get(ctx, "studio", meta.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(after.Spec.Template.Spec.Containers[0].Resources, before.Spec.Template.Spec.Containers[0].Resources) {
		t.Fatal("a refused resize still changed the resources")
	}
}

func TestDevPodStartIsIdempotent(t *testing.T) {
	cfg, err := config.Load("../../configs/server.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	client := fake.NewSimpleClientset()
	m := New(client, nil, cfg)
	ctx := t.Context()
	const ns = "u-alice"
	if _, err := m.DevPods.CreateDevPod(groupContext(ctx), ns, api.CreateDevPodRequest{
		Name: "studio", Flavor: "cpu-small", Image: cfg.Images[0].Name, MaxRuntimeMinutes: -1,
	}, ""); err != nil {
		t.Fatal(err)
	}
	deployments := client.AppsV1().Deployments(ns)
	before, err := deployments.Get(ctx, "studio", meta.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	info, err := m.DevPods.StartDevPod(ctx, ns, "studio")
	if err != nil {
		t.Fatal(err)
	}
	if info.MaxRuntimeMinutes != -1 {
		t.Fatalf("created runtime limit = %d, want off", info.MaxRuntimeMinutes)
	}
	// An idempotent start resets nothing: the runtime clock keeps its original start.
	after, err := deployments.Get(ctx, "studio", meta.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if before.Annotations[startedAt] == "" || before.Annotations[startedAt] != after.Annotations[startedAt] {
		t.Fatalf("started_at moved from %q to %q", before.Annotations[startedAt], after.Annotations[startedAt])
	}
}

func TestArchivedGroupDevPodLifecycle(t *testing.T) {
	ctx := t.Context()
	dsn := filepath.Join(t.TempDir(), "archived.db")
	db := reopenStore(t, dsn)
	defer db.Close()
	raw, err := sql.Open("sqlite", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	for _, stmt := range []string{
		"INSERT INTO groups (id) VALUES ('lab')",
		"INSERT INTO tenants (id,issuer,username,email,namespace,auth_source,status,role,created_at) VALUES ('alice','issuer','alice','','u-alice','local','active','member',1)",
		"INSERT INTO group_members VALUES ('lab','alice','member')",
	} {
		if _, err := raw.ExecContext(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}
	cfg, err := config.Load("../../configs/server.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Billing.Mode = "prepaid"
	if err := db.SeedCatalog(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	const ns, name = "u-alice", "studio"
	labels := maps.Clone(devSelector)
	labels[devPodLabel], labels[groupLabel] = name, "lab"
	d := &apps.Deployment{
		ObjectMeta: meta.ObjectMeta{Namespace: ns, Name: name, Labels: labels},
		Spec: apps.DeploymentSpec{Replicas: ptr.To[int32](1), Template: core.PodTemplateSpec{
			ObjectMeta: meta.ObjectMeta{Labels: map[string]string{devPodLabel: name, groupLabel: "lab"}}}},
	}
	client := fake.NewSimpleClientset(d)
	m := New(client, nil, cfg)
	m.DevPods.dataStore, m.Observer.dataStore = db, db
	archived := "archived"
	if err := db.UpdateGroup(ctx, "lab", api.GroupPatch{Status: &archived}, "admin"); err != nil {
		t.Fatal(err)
	}
	refused := func(what string, err error) {
		t.Helper()
		var detail api.Error
		if !errors.As(err, &detail) || detail.Code != "CONFLICT" || detail.Message != "group is archived" {
			t.Fatalf("%s of an archived group = %v", what, err)
		}
	}
	_, startErr := m.DevPods.StartDevPod(ctx, ns, name)
	refused("start", startErr)
	_, resizeErr := m.DevPods.UpdateDevPod(ctx, ns, name, api.UpdateDevPodRequest{Flavor: "cpu-small"})
	refused("resize", resizeErr)
	current, err := client.AppsV1().Deployments(ns).Get(ctx, name, meta.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	setDevStopReason(current, stopIdle)
	current.Spec.Replicas = ptr.To[int32](0)
	if _, err := client.AppsV1().Deployments(ns).Update(ctx, current, meta.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	_, _, wakeErr := m.DevPods.OpenDevPod(ctx, ns, name, 0)
	refused("idle wake", wakeErr)
}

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
	_, err = m.DevPods.CreateDevPod(groupContext(ctx), ns, api.CreateDevPodRequest{
		Name: "studio", Flavor: "cpu-small", Image: cfg.Images[0].Name, Ports: []int{8888},
	}, "")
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
	if _, err := m.DevPods.UpdateDevPod(ctx, ns, "studio", api.UpdateDevPodRequest{Flavor: "missing"}); err == nil {
		t.Fatal("resize accepted unknown flavor")
	}
	info, err = m.DevPods.UpdateDevPod(ctx, ns, "studio", api.UpdateDevPodRequest{Flavor: "cpu-medium"})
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
	for _, group := range []string{"lab", "other"} {
		if _, err := db.CreateGroup(ctx, api.CreateGroupRequest{DisplayName: group}, "admin"); err != nil {
			t.Fatal(err)
		}
	}
	// Both DevPods belong to the same tenant, so only their groups can tell the hold apart.
	if _, err := m.DevPods.CreateDevPod(groupContext(ctx), u.Namespace, api.CreateDevPodRequest{Name: "studio", Flavor: "cpu-small", Image: "pytorch-cpu"}, ""); err != nil {
		t.Fatal(err)
	}
	other := config.WithGroup(ctx, api.Group{ID: "other"})
	if _, err := m.DevPods.CreateDevPod(other, u.Namespace, api.CreateDevPodRequest{Name: "other-studio", Flavor: "cpu-small", Image: "pytorch-cpu"}, ""); err != nil {
		t.Fatal(err)
	}
	engine := billing.Engine{Store: db, Source: m.Observer, Config: cfg}
	if _, err := db.Credit(ctx, "lab", "adjustment", -10, "", "test", ""); err != nil {
		t.Fatal(err)
	}
	check := func(want string) {
		t.Helper()
		if err := engine.Tick(ctx, time.Now()); err != nil {
			t.Fatal(err)
		}
		for name, reason := range map[string]string{"studio": want, "other-studio": ""} {
			d, err := client.AppsV1().Deployments(u.Namespace).Get(ctx, name, meta.GetOptions{})
			if err != nil {
				t.Fatal(err)
			}
			replicas := int32(0)
			if reason == "" {
				replicas = 1
			}
			if ptr.Deref(d.Spec.Replicas, -1) != replicas || d.Annotations[stopReason] != reason {
				t.Fatalf("billing tick left %s with replicas %v and reason %q, want %d and %q", name, d.Spec.Replicas, d.Annotations[stopReason], replicas, reason)
			}
		}
	}
	check("billing_hold")
	if out, err := m.DevPods.StopDevPod(ctx, u.Namespace, "studio"); err != nil || out.StopReason != "billing_hold" {
		t.Fatalf("stop removed hold: %+v, %v", out, err)
	}
	if _, err := db.Credit(ctx, "lab", "adjustment", 5, "", "test", ""); err != nil {
		t.Fatal(err)
	}
	check("billing_hold")
	if _, err := db.Credit(ctx, "lab", "adjustment", 5, "", "test", ""); err != nil {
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
