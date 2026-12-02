package k8s

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	apps "k8s.io/api/apps/v1"
	core "k8s.io/api/core/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/utils/ptr"
)

func TestDevPodListReadsWorkloadsOnce(t *testing.T) {
	const ns = "test"
	cfg := &config.Config{}
	cfg.Tenant.KueueAPIVersion = "kueue.x-k8s.io/v1beta1"
	gvr := schema.GroupVersionResource{Group: "kueue.x-k8s.io", Version: "v1beta1", Resource: "workloads"}
	var objects, workloads []runtime.Object
	for _, name := range []string{"first", "second"} {
		deployment := &apps.Deployment{
			ObjectMeta: meta.ObjectMeta{Name: name, Namespace: ns, UID: types.UID(name), Labels: devSelector},
			Spec:       apps.DeploymentSpec{Replicas: ptr.To[int32](1)},
		}
		rs := &apps.ReplicaSet{ObjectMeta: meta.ObjectMeta{
			Name: name, Namespace: ns, UID: types.UID(name + "-rs"), Labels: map[string]string{devPodLabel: name},
			OwnerReferences: []meta.OwnerReference{*meta.NewControllerRef(deployment, apps.SchemeGroupVersion.WithKind("Deployment"))},
		}}
		pod := &core.Pod{ObjectMeta: meta.ObjectMeta{
			Name: name, Namespace: ns, UID: types.UID(name + "-pod"), Labels: map[string]string{devPodLabel: name},
			OwnerReferences: []meta.OwnerReference{*meta.NewControllerRef(rs, apps.SchemeGroupVersion.WithKind("ReplicaSet"))},
		}}
		objects = append(objects, deployment, rs, pod)
		workload := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": cfg.Tenant.KueueAPIVersion, "kind": "Workload",
			"status": map[string]any{"admission": map[string]any{"clusterQueue": name}},
		}}
		workload.SetName(name)
		workload.SetNamespace(ns)
		uid := pod.UID
		if name == "second" {
			uid = "stale"
		}
		workload.SetOwnerReferences([]meta.OwnerReference{{Kind: "Pod", Name: pod.Name, UID: uid}})
		workloads = append(workloads, workload)
	}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{gvr: "WorkloadList"}, workloads...)
	manager := New(fake.NewSimpleClientset(objects...), dyn, cfg)
	got, err := manager.DevPods.ListDevPods(t.Context(), ns)
	if err != nil || len(got) != 2 || got[0].Admission == nil || got[0].Admission.ClusterQueue != "first" || got[1].Admission != nil {
		t.Fatalf("unexpected DevPod admissions: %+v, %v", got, err)
	}
	actions := dyn.Actions()
	if len(actions) != 1 || !actions[0].Matches("list", "workloads") || actions[0].GetNamespace() != ns {
		t.Fatalf("expected one namespace Workload list, got %v", actions)
	}
}

func TestDevPodUpdateIdlePolicy(t *testing.T) {
	cfg, err := config.Load("../../configs/server.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Metrics.Enabled = ptr.To(false)
	client := fake.NewSimpleClientset()
	m := New(client, nil, cfg)
	ctx := t.Context()
	const ns, name = "u-alice", "studio"
	req := api.CreateDevPodRequest{Name: name, Flavor: "cpu-small", Image: "pytorch-cpu", OnIdle: "off", IdleTimeoutMinutes: 15}
	created, err := m.DevPods.CreateDevPod(ctx, ns, nil, req)
	if err != nil || created.OnIdle != "off" || created.IdleTimeoutMinutes != 0 {
		t.Fatalf("create with idle off: %+v, %v", created, err)
	}
	deployments := client.AppsV1().Deployments(ns)
	before, err := deployments.Get(ctx, name, meta.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	// Even if an older writer leaves a positive timeout, the policy must win.
	before.Annotations[idleTimeout] = "15"
	touchDevPod(before, time.Now().Add(-time.Hour))
	if _, err := deployments.Update(ctx, before, meta.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := m.DevPods.ReapIdleDevPods(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	if got, err := m.DevPods.GetDevPod(ctx, ns, name); err != nil || got.StopReason != "" {
		t.Fatalf("reaper stopped DevPod with idle off: %+v, %v", got, err)
	}
	for _, patch := range []api.UpdateDevPodRequest{
		{}, {OnIdle: "pause"}, {OnIdle: "off", IdleTimeoutMinutes: ptr.To(-1)},
		{Flavor: "unavailable", OnIdle: "stop"},
	} {
		if _, err := m.DevPods.UpdateDevPod(ctx, ns, name, patch); err == nil {
			t.Fatalf("accepted update %+v", patch)
		}
	}
	if got, err := m.DevPods.GetDevPod(ctx, ns, name); err != nil || got.OnIdle != "off" {
		t.Fatalf("failed update changed DevPod policy: %+v, %v", got, err)
	}
	updated, err := m.DevPods.UpdateDevPod(ctx, ns, name, api.UpdateDevPodRequest{OnIdle: "stop", IdleTimeoutMinutes: ptr.To(0)})
	if err != nil || updated.OnIdle != "stop" || updated.IdleTimeoutMinutes != cfg.Server.DevPodIdleTimeoutMinutes ||
		!updated.LastActiveAt.After(time.Now().Add(-time.Minute)) {
		t.Fatalf("enable auto-stop: %+v, %v", updated, err)
	}
	after, err := deployments.Get(ctx, name, meta.GetOptions{})
	if err != nil || !reflect.DeepEqual(before.Spec, after.Spec) {
		t.Fatalf("idle-only update changed Deployment spec: %v", err)
	}
}

func TestDevPodImageDefaults(t *testing.T) {
	for _, tc := range []struct {
		name        string
		image       string
		ports       []int
		wantCommand []string
		wantPorts   []int
	}{
		{name: "alias", image: "jupyter", wantCommand: []string{"jupyter", "lab"}, wantPorts: []int{8888}},
		{name: "reference with explicit ports", image: "example.com/jupyter:v1", ports: []int{6006}, wantCommand: []string{"jupyter", "lab"}, wantPorts: []int{6006}},
		{name: "no defaults", image: "pytorch-cpu", wantCommand: []string{"/bin/sh", "-c", "exec sleep infinity"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := config.Load("../../configs/server.example.yaml")
			if err != nil {
				t.Fatal(err)
			}
			cfg.Images = append(cfg.Images, config.Image{
				Name: "jupyter", Image: "example.com/jupyter:v1", DevPodCommand: []string{"jupyter", "lab"}, DefaultPorts: []int{8888},
			})
			client := fake.NewSimpleClientset()
			m := New(client, nil, cfg)
			created, err := m.DevPods.CreateDevPod(t.Context(), "u-alice", nil, api.CreateDevPodRequest{
				Name: "studio", Flavor: "cpu-small", Image: tc.image, Ports: tc.ports,
			})
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(created.Ports, tc.wantPorts) {
				t.Errorf("ports = %v, want %v", created.Ports, tc.wantPorts)
			}
			d, err := client.AppsV1().Deployments("u-alice").Get(t.Context(), "studio", meta.GetOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if command := d.Spec.Template.Spec.Containers[0].Command; !slices.Equal(command, tc.wantCommand) {
				t.Errorf("container command = %q, want %q", command, tc.wantCommand)
			}
		})
	}
}

func TestDevPodIdleLifecycle(t *testing.T) {
	cfg, err := config.Load("../../configs/server.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Server.DevPodMaxIdleTimeoutMinutes = 90
	cfg.Metrics.Enabled = ptr.To(false)
	client := fake.NewSimpleClientset()
	m := New(client, nil, cfg)
	ctx := context.Background()
	ns := "u-alice"
	created, err := m.DevPods.CreateDevPod(ctx, ns, nil, api.CreateDevPodRequest{
		Name: "studio", Flavor: "cpu-small", Image: "pytorch-cpu", Ports: []int{8888}, IdleTimeoutMinutes: 100})
	if err != nil || created.Status != "Queued" || created.IdleTimeoutMinutes != 90 {
		t.Fatalf("create DevPod = %+v, %v", created, err)
	}
	deployments := client.AppsV1().Deployments(ns)
	d, err := deployments.Get(ctx, "studio", meta.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got := d.Annotations["next-hephaestus.io/idle-action"]; got != "stop" {
		t.Fatalf("default idle-action annotation = %q, want stop", got)
	}
	spec := d.Spec.Template.Spec
	security := spec.Containers[0].SecurityContext
	if *spec.AutomountServiceAccountToken || *security.Privileged || *security.AllowPrivilegeEscalation ||
		spec.HostNetwork || spec.HostPID || len(spec.Volumes) != 1 || spec.Volumes[0].Name != "workspace" {
		t.Fatalf("unsafe DevPod template: %+v", spec)
	}
	if err := m.DevPods.ReapIdleDevPods(ctx, created.LastActiveAt.Add(90*time.Minute)); err != nil {
		t.Fatal(err)
	}
	active, err := m.DevPods.GetDevPod(ctx, ns, "studio")
	if err != nil || active.Status != "Queued" {
		t.Fatalf("DevPod at expiry = %+v, %v", active, err)
	}
	if err := m.DevPods.ReapIdleDevPods(ctx, created.LastActiveAt.Add(90*time.Minute+time.Second)); err != nil {
		t.Fatal(err)
	}
	stopped, err := m.DevPods.GetDevPod(ctx, ns, "studio")
	if err != nil || stopped.Status != "Stopped" || stopped.StopReason != "idle" || stopped.LastActiveAt != created.LastActiveAt {
		t.Fatalf("idle DevPod = %+v, %v", stopped, err)
	}
	for _, tc := range []struct {
		port int
		code string
	}{{6006, "FORBIDDEN"}, {8888, "NOT_READY"}} {
		_, _, err := m.DevPods.OpenDevPod(ctx, ns, "studio", tc.port)
		var detail api.Error
		if !errors.As(err, &detail) || detail.Code != tc.code {
			t.Fatalf("open port %s = %v", strconv.Itoa(tc.port), err)
		}
	}
	resumed, err := m.DevPods.GetDevPod(ctx, ns, "studio")
	if err != nil || resumed.Status != "Queued" || !resumed.LastActiveAt.After(stopped.LastActiveAt) {
		t.Fatalf("resumed DevPod = %+v, %v", resumed, err)
	}
}
