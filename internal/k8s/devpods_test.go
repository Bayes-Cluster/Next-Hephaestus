package k8s

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/store"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	apps "k8s.io/api/apps/v1"
	core "k8s.io/api/core/v1"
	apie "k8s.io/apimachinery/pkg/api/errors"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
	ktesting "k8s.io/client-go/testing"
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

func TestDevPodReaperPolicies(t *testing.T) {
	for _, tc := range []struct {
		action  string
		runtime int
		// Without metrics, idle detection falls back to the last activity age.
		metrics bool
	}{{action: "delete", runtime: 0, metrics: false}, {action: "off", runtime: 1, metrics: true}} {
		t.Run(tc.action, func(t *testing.T) {
			cfg, err := config.Load("../../configs/server.example.yaml")
			if err != nil {
				t.Fatal(err)
			}
			cfg.Metrics.Enabled = ptr.To(tc.metrics)
			client := fake.NewSimpleClientset()
			m := New(client, nil, cfg)
			// An idle deletion is staged in the store before the DevPod is removed.
			db, err := store.Open(t.Context(), "sqlite", ":memory:")
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			if err := m.Transfers.ConfigureData(db); err != nil {
				t.Fatal(err)
			}
			if err := db.SeedCatalog(t.Context(), cfg); err != nil {
				t.Fatal(err)
			}
			ctx := context.Background()
			created, err := m.DevPods.CreateDevPod(ctx, "u-alice", nil, api.CreateDevPodRequest{
				Name: "studio", Flavor: "cpu-small", Image: "pytorch-cpu", OnIdle: tc.action,
				IdleTimeoutMinutes: 1, MaxRuntimeMinutes: tc.runtime,
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := m.DevPods.ReapIdleDevPods(ctx, created.LastActiveAt.Add(2*time.Minute)); err != nil {
				t.Fatal(err)
			}
			pods, err := client.AppsV1().Deployments("u-alice").List(ctx, meta.ListOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if tc.action == "delete" {
				if len(pods.Items) != 0 {
					t.Fatal("idle DevPod was not deleted")
				}
			} else if len(pods.Items) != 1 || devStopReason(&pods.Items[0]) != stopRuntime {
				t.Fatal("DevPod did not stop at its runtime limit")
			}
		})
	}
}

func TestDevPodMaxRuntimeLifecycle(t *testing.T) {
	cfg, err := config.Load("../../configs/server.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Metrics.Enabled = ptr.To(false)
	client := fake.NewSimpleClientset()
	m := New(client, nil, cfg)
	ctx := t.Context()
	const ns, name = "u-alice", "studio"
	if _, err := m.DevPods.CreateDevPod(ctx, ns, nil, api.CreateDevPodRequest{Name: name, Flavor: "cpu-small", Image: "pytorch-cpu", MaxRuntimeMinutes: -1}); err == nil {
		t.Fatal("accepted a negative runtime limit")
	}
	created, err := m.DevPods.CreateDevPod(ctx, ns, nil, api.CreateDevPodRequest{
		Name: name, Flavor: "cpu-small", Image: "pytorch-cpu", OnIdle: "off", MaxRuntimeMinutes: 1,
	})
	if err != nil || created.MaxRuntimeMinutes != 1 {
		t.Fatalf("create DevPod = %+v, %v", created, err)
	}
	deployments := client.AppsV1().Deployments(ns)
	d, err := deployments.Get(ctx, name, meta.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now().Add(-2 * time.Hour).UTC().Truncate(time.Second)
	d.Annotations[startedAt] = start.Format(time.RFC3339Nano)
	touchDevPod(d, time.Now())
	if _, err := deployments.Update(ctx, d, meta.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	reason := func() string {
		t.Helper()
		current, err := deployments.Get(ctx, name, meta.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		return devStopReason(current)
	}
	reap := func(now time.Time) {
		t.Helper()
		if err := m.DevPods.ReapIdleDevPods(ctx, now); err != nil {
			t.Fatal(err)
		}
	}
	// Activity extends the idle window but never the runtime limit.
	reap(start.Add(59 * time.Second))
	if got := reason(); got != "" {
		t.Fatalf("DevPod stopped %q before its runtime limit", got)
	}
	reap(start.Add(time.Minute))
	if got := reason(); got != stopRuntime {
		t.Fatalf("DevPod at its runtime limit has stop reason %q", got)
	}
	var detail api.Error
	if _, _, err := m.DevPods.OpenDevPod(ctx, ns, name, 0); !errors.As(err, &detail) || detail.Code != "DEV_POD_STOPPED" {
		t.Fatalf("runtime stop auto-woke: %v", err)
	}
	if _, err := m.DevPods.UpdateDevPod(ctx, ns, name, api.UpdateDevPodRequest{MaxRuntimeMinutes: ptr.To(-1)}); err == nil || reason() != stopRuntime {
		t.Fatalf("accepted a negative runtime limit: %v", err)
	}
	// Only an explicit start resumes it, and that restarts the runtime clock:
	// half a minute later is past the old limit but inside the new one.
	if _, err := m.DevPods.StartDevPod(ctx, ns, name); err != nil {
		t.Fatal(err)
	}
	reap(time.Now().Add(30 * time.Second))
	if got := reason(); got != "" {
		t.Fatalf("resumed DevPod stopped again with %q", got)
	}
	// Zero clears the limit when the platform sets no default.
	updated, err := m.DevPods.UpdateDevPod(ctx, ns, name, api.UpdateDevPodRequest{MaxRuntimeMinutes: ptr.To(0)})
	if err != nil || updated.MaxRuntimeMinutes != 0 {
		t.Fatalf("clear runtime limit = %+v, %v", updated, err)
	}
	// A Deployment without a runtime clock gets one when a limit is set.
	if d, err = deployments.Get(ctx, name, meta.GetOptions{}); err != nil {
		t.Fatal(err)
	}
	delete(d.Annotations, startedAt)
	if _, err := deployments.Update(ctx, d, meta.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.DevPods.UpdateDevPod(ctx, ns, name, api.UpdateDevPodRequest{MaxRuntimeMinutes: ptr.To(5)}); err != nil {
		t.Fatal(err)
	}
	if d, err = deployments.Get(ctx, name, meta.GetOptions{}); err != nil || d.Annotations[startedAt] == "" {
		t.Fatalf("runtime clock after setting a limit = %q, %v", d.Annotations[startedAt], err)
	}
}

func TestDevPodRuntimeLimits(t *testing.T) {
	cfg, err := config.Load("../../configs/server.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Server.DevPodMaxRuntimeMinutes, cfg.Server.DevPodMaxRuntimeLimitMinutes = 30, 60
	m := New(fake.NewSimpleClientset(), nil, cfg)
	for _, tc := range []struct{ request, want int }{{0, 30}, {45, 45}, {600, 60}} {
		created, err := m.DevPods.CreateDevPod(t.Context(), "u-alice", nil, api.CreateDevPodRequest{
			Name: "studio-" + strconv.Itoa(tc.request), Flavor: "cpu-small", Image: "pytorch-cpu", MaxRuntimeMinutes: tc.request,
		})
		if err != nil || created.MaxRuntimeMinutes != tc.want {
			t.Fatalf("max_runtime_minutes %d = %+v, %v; want %d", tc.request, created, err, tc.want)
		}
	}
}

func TestDevPodReaperRecordsEvents(t *testing.T) {
	cfg, err := config.Load("../../configs/server.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Metrics.Enabled = ptr.To(false)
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
	if err := m.Transfers.ConfigureData(db); err != nil {
		t.Fatal(err)
	}
	if err := db.SeedCatalog(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	for _, req := range []api.CreateDevPodRequest{
		{Name: "ephemeral", Flavor: "cpu-small", Image: "pytorch-cpu", OnIdle: "delete", IdleTimeoutMinutes: 1},
		{Name: "longrun", Flavor: "cpu-small", Image: "pytorch-cpu", MaxRuntimeMinutes: 1},
	} {
		if _, err := m.DevPods.CreateDevPod(ctx, u.Namespace, nil, req); err != nil {
			t.Fatal(err)
		}
	}
	// The fake client leaves UIDs empty; events are keyed by the instance UID.
	deployments := client.AppsV1().Deployments(u.Namespace)
	for _, name := range []string{"ephemeral", "longrun"} {
		d, err := deployments.Get(ctx, name, meta.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		d.UID = types.UID(name)
		if _, err := deployments.Update(ctx, d, meta.UpdateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	if err := m.DevPods.ReapIdleDevPods(ctx, time.Now().Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	left, err := client.AppsV1().Deployments(u.Namespace).List(ctx, meta.ListOptions{})
	if err != nil || len(left.Items) != 1 || left.Items[0].Name != "longrun" || devStopReason(&left.Items[0]) != stopRuntime {
		t.Fatalf("DevPods after reaping = %+v, %v", left, err)
	}
	events, err := db.Events(ctx, u.ID, 0, 10)
	if err != nil {
		t.Fatal(err)
	}
	var kinds []string
	for _, event := range events {
		kinds = append(kinds, event.Kind)
	}
	if !slices.Equal(kinds, []string{"devpod.idle_deleted", "devpod.max_runtime_stopped"}) {
		t.Fatalf("recorded events = %v", kinds)
	}
}

// newIdleDeleteDevPod serves a DevPod that is due for idle deletion from the store at dsn.
// It returns the client, the manager, the tenant, and a time past the idle timeout.
func newIdleDeleteDevPod(t *testing.T, dsn string) (*fake.Clientset, *Services, api.AdminTenantInfo, time.Time) {
	t.Helper()
	cfg, err := config.Load("../../configs/server.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Metrics.Enabled = ptr.To(false)
	ctx := t.Context()
	db, err := store.Open(ctx, "sqlite", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	u, err := db.UpsertIdentity(ctx, api.UserInfo{Issuer: "test", Subject: "alice", Username: "alice"}, true, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	client := fake.NewSimpleClientset()
	m := New(client, nil, cfg)
	if err := m.Transfers.ConfigureData(db); err != nil {
		t.Fatal(err)
	}
	if err := db.SeedCatalog(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	created, err := m.DevPods.CreateDevPod(ctx, u.Namespace, nil, api.CreateDevPodRequest{
		Name: "studio", Flavor: "cpu-small", Image: "pytorch-cpu", OnIdle: "delete", IdleTimeoutMinutes: 1})
	if err != nil {
		t.Fatal(err)
	}
	// The fake client leaves identities empty; events are keyed by the instance UID.
	deployments := client.AppsV1().Deployments(u.Namespace)
	d, err := deployments.Get(ctx, created.Name, meta.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	d.UID, d.ResourceVersion = types.UID(created.Name), "7"
	if _, err := deployments.Update(ctx, d, meta.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	return client, m, u, created.LastActiveAt.Add(2 * time.Minute)
}

func tenantEventKinds(t *testing.T, db *store.Store, tenantID string) []string {
	t.Helper()
	events, err := db.Events(t.Context(), tenantID, 0, 10)
	if err != nil {
		t.Fatal(err)
	}
	var kinds []string
	for _, event := range events {
		kinds = append(kinds, event.Kind)
	}
	return kinds
}

func TestDevPodIdleDeleteConflict(t *testing.T) {
	client, m, u, idleAt := newIdleDeleteDevPod(t, ":memory:")
	ctx := t.Context()
	// User activity moved the Deployment past the version the reaper listed, so the
	// API server rejects the guarded deletion.
	conflict := true
	client.PrependReactor("delete", "deployments", func(action ktesting.Action) (bool, runtime.Object, error) {
		if !conflict {
			return false, nil, nil
		}
		preconditions := action.(ktesting.DeleteAction).GetDeleteOptions().Preconditions
		if preconditions == nil || preconditions.ResourceVersion == nil || *preconditions.ResourceVersion != "7" ||
			preconditions.UID == nil || *preconditions.UID != "studio" {
			t.Fatalf("idle delete preconditions = %+v, want the listed version 7 of instance studio", preconditions)
		}
		return true, nil, apie.NewConflict(apps.Resource("deployments"), "studio", errors.New("resource version changed"))
	})
	if err := m.DevPods.ReapIdleDevPods(ctx, idleAt); err != nil {
		t.Fatalf("a refused idle deletion is a reaper failure: %v", err)
	}
	if _, err := client.AppsV1().Deployments(u.Namespace).Get(ctx, "studio", meta.GetOptions{}); err != nil {
		t.Fatalf("a refused idle deletion removed the DevPod: %v", err)
	}
	if kinds := tenantEventKinds(t, m.DevPods.dataStore, u.ID); len(kinds) != 0 {
		t.Fatalf("a refused idle deletion recorded %v", kinds)
	}
	conflict = false
	if err := m.DevPods.ReapIdleDevPods(ctx, idleAt); err != nil {
		t.Fatal(err)
	}
	if _, err := client.AppsV1().Deployments(u.Namespace).Get(ctx, "studio", meta.GetOptions{}); !apie.IsNotFound(err) {
		t.Fatalf("the retried idle deletion left the DevPod: %v", err)
	}
	if kinds := tenantEventKinds(t, m.DevPods.dataStore, u.ID); !slices.Equal(kinds, []string{"devpod.idle_deleted"}) {
		t.Fatalf("events around the retried idle deletion = %v", kinds)
	}
}

func TestDevPodIdleDeleteEventIdentity(t *testing.T) {
	client, m, u, idleAt := newIdleDeleteDevPod(t, ":memory:")
	ctx := t.Context()
	// A delivery that committed before it reported a failure must not leave a second event.
	d, err := client.AppsV1().Deployments(u.Namespace).Get(ctx, "studio", meta.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	d.Annotations[devPodEventAnnotation] = api.DevPodIdleDelete
	if err := m.Observer.recordDevPodStop(ctx, m.DevPods.dataStore, d); err != nil {
		t.Fatal(err)
	}
	if err := m.DevPods.ReapIdleDevPods(ctx, idleAt); err != nil {
		t.Fatal(err)
	}
	if kinds := tenantEventKinds(t, m.DevPods.dataStore, u.ID); !slices.Equal(kinds, []string{"devpod.idle_deleted"}) {
		t.Fatalf("one idle deletion recorded %v", kinds)
	}
}

func TestDevPodIdleDeleteWaitsForStore(t *testing.T) {
	dsn := filepath.Join(t.TempDir(), "events.db")
	client, m, u, idleAt := newIdleDeleteDevPod(t, dsn)
	ctx := t.Context()
	// The store goes away before the DevPod turns idle: nothing is removed while
	// its event cannot be staged.
	if err := m.DevPods.dataStore.Close(); err != nil {
		t.Fatal(err)
	}
	if err := m.DevPods.ReapIdleDevPods(ctx, idleAt); err == nil {
		t.Fatal("the unavailable store was not surfaced")
	}
	if _, err := client.AppsV1().Deployments(u.Namespace).Get(ctx, "studio", meta.GetOptions{}); err != nil {
		t.Fatalf("an unavailable store let the idle DevPod be removed: %v", err)
	}
	db, err := store.Open(ctx, "sqlite", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	m.DevPods.dataStore = db
	if err := m.DevPods.ReapIdleDevPods(ctx, idleAt); err != nil {
		t.Fatal(err)
	}
	if _, err := client.AppsV1().Deployments(u.Namespace).Get(ctx, "studio", meta.GetOptions{}); !apie.IsNotFound(err) {
		t.Fatalf("the idle DevPod survived the recovered store: %v", err)
	}
	if kinds := tenantEventKinds(t, db, u.ID); !slices.Equal(kinds, []string{"devpod.idle_deleted"}) {
		t.Fatalf("events once the store recovered = %v", kinds)
	}
}

// electLeader hands the cluster and the store to a fresh replica, as a lease
// failover does: nothing the previous leader held in memory survives.
func electLeader(t *testing.T, client *fake.Clientset, cfg *config.Config, db *store.Store) *DevPods {
	t.Helper()
	m := New(client, nil, cfg)
	if err := m.Transfers.ConfigureData(db); err != nil {
		t.Fatal(err)
	}
	return m.DevPods
}

func TestDevPodIdleDeleteSurvivesLeaderRestart(t *testing.T) {
	dsn := filepath.Join(t.TempDir(), "events.db")
	client, m, u, idleAt := newIdleDeleteDevPod(t, dsn)
	ctx := t.Context()
	// The store is lost after the deletion commits and before its event is written.
	client.PrependReactor("delete", "deployments", func(ktesting.Action) (bool, runtime.Object, error) {
		return false, nil, m.DevPods.dataStore.Close()
	})
	if err := m.DevPods.ReapIdleDevPods(ctx, idleAt); err == nil {
		t.Fatal("the refused event write was not surfaced")
	}
	if _, err := client.AppsV1().Deployments(u.Namespace).Get(ctx, "studio", meta.GetOptions{}); !apie.IsNotFound(err) {
		t.Fatalf("the idle DevPod was not removed: %v", err)
	}
	// Nothing in the cluster remembers the deletion, so a restarted leader can
	// only find it in the store.
	db, err := store.Open(ctx, "sqlite", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	leader := electLeader(t, client, m.DevPods.cfg, db)
	if err := leader.ReapIdleDevPods(ctx, idleAt); err != nil {
		t.Fatal(err)
	}
	if kinds := tenantEventKinds(t, db, u.ID); !slices.Equal(kinds, []string{"devpod.idle_deleted"}) {
		t.Fatalf("events after the restart = %v", kinds)
	}
	if err := leader.ReapIdleDevPods(ctx, idleAt); err != nil {
		t.Fatal(err)
	}
	if kinds := tenantEventKinds(t, db, u.ID); len(kinds) != 1 {
		t.Fatalf("a later pass changed the recorded events: %v", kinds)
	}
}

func TestDevPodIdleDeleteFailsOver(t *testing.T) {
	for _, tc := range []struct {
		name string
		// Something else rewrote the DevPod while the deletion was in flight, so
		// the staged guard is stale although the DevPod is still idle.
		rewritten bool
	}{{name: "unchanged DevPod"}, {name: "rewritten DevPod", rewritten: true}} {
		t.Run(tc.name, func(t *testing.T) {
			client, m, u, idleAt := newIdleDeleteDevPod(t, ":memory:")
			ctx := t.Context()
			// The leader is lost with its deletion in flight, before the API server applies it.
			attempts := 0
			client.PrependReactor("delete", "deployments", func(action ktesting.Action) (bool, runtime.Object, error) {
				attempts++
				preconditions := action.(ktesting.DeleteAction).GetDeleteOptions().Preconditions
				// The new leader replays under the staged version, and only a decision of
				// its own deletes under the version it listed.
				version := "7"
				if tc.rewritten && attempts == 3 {
					version = "8"
				}
				if preconditions == nil || preconditions.ResourceVersion == nil || *preconditions.ResourceVersion != version ||
					preconditions.UID == nil || *preconditions.UID != "studio" {
					t.Fatalf("idle delete attempt %d preconditions = %+v, want version %s of instance studio", attempts, preconditions, version)
				}
				switch {
				case attempts == 1:
					return true, nil, errors.New("connection lost")
				case tc.rewritten && attempts == 2:
					return true, nil, apie.NewConflict(apps.Resource("deployments"), "studio", errors.New("resource version changed"))
				}
				return false, nil, nil
			})
			if err := m.DevPods.ReapIdleDevPods(ctx, idleAt); err == nil {
				t.Fatal("the lost deletion was not surfaced")
			}
			if tc.rewritten {
				d, err := client.AppsV1().Deployments(u.Namespace).Get(ctx, "studio", meta.GetOptions{})
				if err != nil {
					t.Fatal(err)
				}
				d.ResourceVersion = "8"
				if _, err := client.AppsV1().Deployments(u.Namespace).Update(ctx, d, meta.UpdateOptions{}); err != nil {
					t.Fatal(err)
				}
			}
			leader := electLeader(t, client, m.DevPods.cfg, m.DevPods.dataStore)
			if err := leader.ReapIdleDevPods(ctx, idleAt); err != nil {
				t.Fatal(err)
			}
			if _, err := client.AppsV1().Deployments(u.Namespace).Get(ctx, "studio", meta.GetOptions{}); !apie.IsNotFound(err) {
				t.Fatalf("the new leader left the idle DevPod: %v", err)
			}
			if kinds := tenantEventKinds(t, m.DevPods.dataStore, u.ID); !slices.Equal(kinds, []string{"devpod.idle_deleted"}) {
				t.Fatalf("events after the failover = %v", kinds)
			}
		})
	}
}

func TestDevPodIdleDeleteFailoverSparesActiveDevPod(t *testing.T) {
	client, m, u, idleAt := newIdleDeleteDevPod(t, ":memory:")
	ctx := t.Context()
	// The leader is lost with its deletion in flight; the API server never applies it.
	refusing, attempts := true, 0
	client.PrependReactor("delete", "deployments", func(action ktesting.Action) (bool, runtime.Object, error) {
		if !refusing {
			return false, nil, nil
		}
		attempts++
		preconditions := action.(ktesting.DeleteAction).GetDeleteOptions().Preconditions
		if preconditions == nil || preconditions.ResourceVersion == nil || *preconditions.ResourceVersion != "7" ||
			preconditions.UID == nil || *preconditions.UID != "studio" {
			t.Fatalf("idle delete attempt %d preconditions = %+v, want version 7 of instance studio", attempts, preconditions)
		}
		if attempts == 1 {
			return true, nil, errors.New("connection lost")
		}
		return true, nil, apie.NewConflict(apps.Resource("deployments"), "studio", errors.New("resource version changed"))
	})
	if err := m.DevPods.ReapIdleDevPods(ctx, idleAt); err == nil {
		t.Fatal("the lost deletion was not surfaced")
	}
	// The user resumes the DevPod while no leader holds its deletion.
	d, err := client.AppsV1().Deployments(u.Namespace).Get(ctx, "studio", meta.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	d.ResourceVersion = "8"
	touchDevPod(d, idleAt)
	if _, err := client.AppsV1().Deployments(u.Namespace).Update(ctx, d, meta.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	leader := electLeader(t, client, m.DevPods.cfg, m.DevPods.dataStore)
	if err := leader.ReapIdleDevPods(ctx, idleAt); err != nil {
		t.Fatal(err)
	}
	if _, err := client.AppsV1().Deployments(u.Namespace).Get(ctx, "studio", meta.GetOptions{}); err != nil {
		t.Fatalf("the new leader deleted the resumed DevPod: %v", err)
	}
	if kinds := tenantEventKinds(t, m.DevPods.dataStore, u.ID); len(kinds) != 0 {
		t.Fatalf("a refused idle deletion recorded %v", kinds)
	}
	// The user later removes the DevPod: a refused guard leaves nothing to replay,
	// so no leader reports the removal as an idle deletion.
	refusing = false
	if err := client.AppsV1().Deployments(u.Namespace).Delete(ctx, "studio", meta.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := electLeader(t, client, m.DevPods.cfg, m.DevPods.dataStore).ReapIdleDevPods(ctx, idleAt); err != nil {
		t.Fatal(err)
	}
	if kinds := tenantEventKinds(t, m.DevPods.dataStore, u.ID); len(kinds) != 0 {
		t.Fatalf("a user removal of a spared DevPod recorded %v", kinds)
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
