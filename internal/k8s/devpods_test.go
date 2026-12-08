package k8s

import (
	"context"
	"database/sql"
	"errors"
	"maps"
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

func TestBindStoppingPodSelectsUniqueActiveOwner(t *testing.T) {
	for _, tc := range []struct {
		name, failedName, activeName, want string
	}{
		{"failed first", "a-failed", "b-running", "replacement"},
		{"active first", "b-failed", "a-running", "replacement"},
		{"failed only", "a-failed", "", ""},
		{"multiple active", "", "b-running", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := &apps.Deployment{ObjectMeta: meta.ObjectMeta{Name: "studio", Namespace: "ns", UID: "deployment"}}
			rs := &apps.ReplicaSet{ObjectMeta: meta.ObjectMeta{Name: "rs", Namespace: d.Namespace, UID: "rs",
				Labels: map[string]string{devPodLabel: d.Name}, OwnerReferences: []meta.OwnerReference{*meta.NewControllerRef(d, apps.SchemeGroupVersion.WithKind("Deployment"))}}}
			now := meta.Now()
			pod := func(name string, uid types.UID, phase core.PodPhase) *core.Pod {
				return &core.Pod{ObjectMeta: meta.ObjectMeta{Name: name, Namespace: d.Namespace, UID: uid, CreationTimestamp: now,
					Labels: map[string]string{devPodLabel: d.Name}, OwnerReferences: []meta.OwnerReference{*meta.NewControllerRef(rs, apps.SchemeGroupVersion.WithKind("ReplicaSet"))}},
					Status: core.PodStatus{Phase: phase}}
			}
			deleting := pod("deleting", "deleting", core.PodRunning)
			deleting.DeletionTimestamp = &now
			foreign := pod("foreign", "foreign", core.PodRunning)
			foreign.OwnerReferences[0].UID = "old-rs"
			objects := []runtime.Object{rs, deleting, foreign}
			if tc.failedName != "" {
				objects = append(objects, pod(tc.failedName, "failed", core.PodFailed))
			}
			if tc.activeName != "" {
				objects = append(objects, pod(tc.activeName, "replacement", core.PodRunning))
			}
			if tc.name == "multiple active" {
				objects = append(objects, pod("other", "other", core.PodRunning))
			}
			m := New(fake.NewSimpleClientset(objects...), nil, &config.Config{}).DevPods
			m.historyStore = &store.Store{}
			m.bindStoppingPod(t.Context(), d)
			if got := d.Annotations[historyStoppedPod]; got != tc.want {
				t.Fatalf("bound Pod UID = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestUnlabelledDevPodBillingLifecycle(t *testing.T) {
	ctx := t.Context()
	dsn := filepath.Join(t.TempDir(), "devpod.db")
	db := reopenStore(t, dsn)
	defer db.Close()
	raw, err := sql.Open("sqlite", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	for _, stmt := range []string{
		"INSERT INTO groups (id) VALUES ('lab'),('other')",
		"INSERT INTO tenants (id,issuer,username,email,namespace,auth_source,status,role,created_at,default_group_id) VALUES ('alice','issuer','alice','','u-alice','local','active','member',1,'other')",
		"INSERT INTO group_members VALUES ('lab','alice','member'),('other','alice','member')",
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
	d := &apps.Deployment{
		ObjectMeta: meta.ObjectMeta{Namespace: ns, Name: name, Labels: maps.Clone(devSelector)},
		Spec:       apps.DeploymentSpec{Replicas: ptr.To[int32](0), Template: core.PodTemplateSpec{ObjectMeta: meta.ObjectMeta{Labels: map[string]string{devPodLabel: name}}}},
	}
	setDevStopReason(d, stopManual)
	d.Labels[devPodLabel] = name
	pod := &core.Pod{
		ObjectMeta: meta.ObjectMeta{Namespace: ns, Name: "studio-running", UID: "pod", Labels: map[string]string{
			managedLabel: managedValue, kindLabel: api.KindDevPod, meterNameLabel: name, flavorLabel: "cpu-small",
		}},
		Status: core.PodStatus{Phase: core.PodRunning},
	}
	client := fake.NewSimpleClientset(d, pod)
	m := New(client, nil, cfg)
	m.DevPods.dataStore, m.Observer.dataStore = db, db
	// A DevPod without a billing group is metered under no group and refuses every lifecycle
	// operation: the legacy attribution no longer exists.
	samples, err := m.Observer.BillingSamples(ctx)
	if err != nil || len(samples) != 0 {
		t.Fatalf("unlabelled running pod samples = %+v, %v", samples, err)
	}
	_, startErr := m.DevPods.StartDevPod(ctx, ns, name)
	var denied api.Error
	if !errors.As(startErr, &denied) || denied.Code != "FORBIDDEN" {
		t.Fatalf("start of an unlabelled DevPod = %v, want FORBIDDEN", startErr)
	}
	if _, err := m.DevPods.CreateDevPod(config.WithGroup(ctx, api.Group{ID: "lab"}), ns, api.CreateDevPodRequest{
		Name: "new-studio", Flavor: "cpu-small", Image: "pytorch-cpu",
	}, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := raw.ExecContext(ctx, "DELETE FROM group_members WHERE tenant_id='alice' AND group_id='lab'"); err != nil {
		t.Fatal(err)
	}
	_, startErr = m.DevPods.StartDevPod(ctx, ns, "new-studio")
	_, resizeErr := m.DevPods.UpdateDevPod(ctx, ns, "new-studio", api.UpdateDevPodRequest{Flavor: "cpu-small"})
	_, updateErr := m.DevPods.UpdateDevPod(ctx, ns, "new-studio", api.UpdateDevPodRequest{OnIdle: "off"})
	_, _, openErr := m.DevPods.OpenDevPod(ctx, ns, "new-studio", 0)
	for operation, err := range map[string]error{"start": startErr, "resize": resizeErr, "policy update": updateErr, "open": openErr} {
		if !errors.As(err, &denied) || denied.Code != "FORBIDDEN" {
			t.Errorf("%s after revocation: %v", operation, err)
		}
	}
	if _, err := m.DevPods.StopDevPod(ctx, ns, "new-studio"); err != nil {
		t.Fatal(err)
	}
	current, err := client.AppsV1().Deployments(ns).Get(ctx, "new-studio", meta.GetOptions{})
	if err != nil || current.Labels[groupLabel] != "lab" || current.Spec.Template.Labels[groupLabel] != "lab" {
		t.Fatalf("billing assignment changed: %+v, %v", current, err)
	}
	if err := m.DevPods.DeleteDevPod(ctx, ns, "new-studio", ""); err != nil {
		t.Fatal(err)
	}
}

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
	created, err := m.DevPods.CreateDevPod(groupContext(ctx), ns, req, "")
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

func TestDevPodUpdatePorts(t *testing.T) {
	cfg, err := config.Load("../../configs/server.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Metrics.Enabled = ptr.To(false)
	client := fake.NewSimpleClientset()
	m := New(client, nil, cfg)
	ctx := t.Context()
	const ns, name = "u-alice", "studio"
	created, err := m.DevPods.CreateDevPod(groupContext(ctx), ns, api.CreateDevPodRequest{
		Name: name, Flavor: "cpu-small", Image: cfg.Images[0].Name, Ports: []int{8888, 8080},
	}, "")
	if err != nil || !slices.Equal(created.Ports, []int{8888, 8080}) {
		t.Fatalf("create with ports: %+v, %v", created, err)
	}
	deployments := client.AppsV1().Deployments(ns)
	before, err := deployments.Get(ctx, name, meta.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if before.Annotations[devPorts] != "8888,8080" {
		t.Fatalf("create wrote ports annotation %q, want 8888,8080", before.Annotations[devPorts])
	}
	uid := before.UID

	// A ports-only update must keep the pod template byte-identical: under the Recreate
	// strategy any template change would kill the running pod.
	updated, err := m.DevPods.UpdateDevPod(ctx, ns, name, api.UpdateDevPodRequest{Ports: &[]int{9000}})
	if err != nil || !slices.Equal(updated.Ports, []int{9000}) {
		t.Fatalf("update ports: %+v, %v", updated, err)
	}
	after, err := deployments.Get(ctx, name, meta.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if after.UID != uid {
		t.Fatalf("ports update recreated the Deployment: %s -> %s", uid, after.UID)
	}
	if !reflect.DeepEqual(before.Spec, after.Spec) {
		t.Fatal("ports update changed the pod template")
	}
	if after.Annotations[devPorts] != "9000" {
		t.Fatalf("ports annotation = %q, want 9000", after.Annotations[devPorts])
	}

	// The proxy whitelist follows the annotation on the next read: the declared port gets
	// past the whitelist to the readiness gate, the removed one never does.
	_, _, err = m.DevPods.OpenDevPod(ctx, ns, name, 9000)
	var notReady api.Error
	if !errors.As(err, &notReady) || notReady.Code != "NOT_READY" {
		t.Fatalf("new port: %v, want NOT_READY past the whitelist", err)
	}
	var forbidden api.Error
	if _, _, err := m.DevPods.OpenDevPod(ctx, ns, name, 8888); !errors.As(err, &forbidden) || forbidden.Code != "FORBIDDEN" {
		t.Fatalf("removed port: %v, want FORBIDDEN", err)
	}

	// Invalid lists are refused, an empty list clears, and an omitted list keeps ports.
	for _, ports := range [][]int{{700}, {9000, 9000}} {
		if _, err := m.DevPods.UpdateDevPod(ctx, ns, name, api.UpdateDevPodRequest{Ports: &ports}); err == nil {
			t.Fatalf("accepted ports %v", ports)
		}
	}
	if _, err := m.DevPods.UpdateDevPod(ctx, ns, name, api.UpdateDevPodRequest{Ports: &[]int{}}); err != nil {
		t.Fatal(err)
	}
	if got, err := m.DevPods.GetDevPod(ctx, ns, name); err != nil || len(got.Ports) != 0 {
		t.Fatalf("cleared ports: %+v, %v", got, err)
	}
	if _, err := m.DevPods.UpdateDevPod(ctx, ns, name, api.UpdateDevPodRequest{Ports: &[]int{7000}}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.DevPods.UpdateDevPod(ctx, ns, name, api.UpdateDevPodRequest{OnIdle: "off"}); err != nil {
		t.Fatal(err)
	}
	if got, err := m.DevPods.GetDevPod(ctx, ns, name); err != nil || !slices.Equal(got.Ports, []int{7000}) {
		t.Fatalf("policy update kept ports: %+v, %v", got, err)
	}
	if _, err := m.DevPods.UpdateDevPod(ctx, ns, name, api.UpdateDevPodRequest{}); err == nil {
		t.Fatal("accepted an empty update")
	}
}

func TestDevPodPortsFallbackAndResizeConverge(t *testing.T) {
	cfg, err := config.Load("../../configs/server.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Metrics.Enabled = ptr.To(false)
	client := fake.NewSimpleClientset()
	m := New(client, nil, cfg)
	ctx := t.Context()
	const ns, name = "u-alice", "studio"
	if _, err := m.DevPods.CreateDevPod(groupContext(ctx), ns, api.CreateDevPodRequest{
		Name: name, Flavor: "cpu-small", Image: cfg.Images[0].Name, Ports: []int{8888, 8080},
	}, ""); err != nil {
		t.Fatal(err)
	}
	deployments := client.AppsV1().Deployments(ns)
	// Strip the annotation to stand in for a Deployment created before ports moved there.
	d, err := deployments.Get(ctx, name, meta.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	delete(d.Annotations, devPorts)
	if _, err := deployments.Update(ctx, d, meta.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	// The template ports still serve as the whitelist.
	if got, err := m.DevPods.GetDevPod(ctx, ns, name); err != nil || !slices.Equal(got.Ports, []int{8888, 8080}) {
		t.Fatalf("annotation-less DevPod ports: %+v, %v", got, err)
	}
	// A hand-corrupted annotation falls back to the template on read as well.
	d, err = deployments.Get(ctx, name, meta.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	d.Annotations[devPorts] = "abc"
	if _, err := deployments.Update(ctx, d, meta.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	if got, err := m.DevPods.GetDevPod(ctx, ns, name); err != nil || !slices.Equal(got.Ports, []int{8888, 8080}) {
		t.Fatalf("corrupt annotation ports: %+v, %v", got, err)
	}
	// A resize rewrites the pod template, so it restates the effective whitelist on the
	// annotation: the corrupt value must be corrected to the template ports.
	if _, err := m.DevPods.UpdateDevPod(ctx, ns, name, api.UpdateDevPodRequest{Flavor: "cpu-medium"}); err != nil {
		t.Fatal(err)
	}
	resized, err := deployments.Get(ctx, name, meta.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if resized.Annotations[devPorts] != "8888,8080" {
		t.Fatalf("resize left ports annotation %q, want the template ports 8888,8080", resized.Annotations[devPorts])
	}
	// With the annotation absent entirely, a resize restates the template ports too.
	delete(resized.Annotations, devPorts)
	if _, err := deployments.Update(ctx, resized, meta.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.DevPods.UpdateDevPod(ctx, ns, name, api.UpdateDevPodRequest{Flavor: "cpu-small"}); err != nil {
		t.Fatal(err)
	}
	resized, err = deployments.Get(ctx, name, meta.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if resized.Annotations[devPorts] != "8888,8080" {
		t.Fatalf("resize onto an annotation-less DevPod wrote %q, want 8888,8080", resized.Annotations[devPorts])
	}
	// An annotation-only ports update still leaves the template untouched.
	before, err := deployments.Get(ctx, name, meta.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.DevPods.UpdateDevPod(ctx, ns, name, api.UpdateDevPodRequest{Ports: &[]int{9000}}); err != nil {
		t.Fatal(err)
	}
	after, err := deployments.Get(ctx, name, meta.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(before.Spec, after.Spec) {
		t.Fatal("ports update changed the pod template of an annotation-less DevPod")
	}
	if after.Annotations[devPorts] != "9000" {
		t.Fatalf("ports annotation = %q, want 9000", after.Annotations[devPorts])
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
			created, err := m.DevPods.CreateDevPod(groupContext(t.Context()), "u-alice", api.CreateDevPodRequest{
				Name: "studio", Flavor: "cpu-small", Image: tc.image, Ports: tc.ports,
			}, "")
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
			if want := encodeDevPodPorts(tc.wantPorts); d.Annotations[devPorts] != want {
				t.Errorf("ports annotation = %q, want %q", d.Annotations[devPorts], want)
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
			// An idle deletion records its event in the store.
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
			created, err := m.DevPods.CreateDevPod(groupContext(ctx), "u-alice", api.CreateDevPodRequest{
				Name: "studio", Flavor: "cpu-small", Image: "pytorch-cpu", OnIdle: tc.action,
				IdleTimeoutMinutes: 1, MaxRuntimeMinutes: tc.runtime,
			}, "")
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
	// A negative limit turns the runtime limit off explicitly instead of refusing.
	off, err := m.DevPods.CreateDevPod(groupContext(ctx), ns, api.CreateDevPodRequest{Name: name, Flavor: "cpu-small", Image: "pytorch-cpu", MaxRuntimeMinutes: -1}, "")
	if err != nil || off.MaxRuntimeMinutes != -1 {
		t.Fatalf("create with the limit off = %+v, %v", off, err)
	}
	if err := client.AppsV1().Deployments(ns).Delete(ctx, name, meta.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	created, err := m.DevPods.CreateDevPod(groupContext(ctx), ns, api.CreateDevPodRequest{
		Name: name, Flavor: "cpu-small", Image: "pytorch-cpu", OnIdle: "off", MaxRuntimeMinutes: 1,
	}, "")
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
	// A negative limit turns the runtime limit off: the update succeeds without resuming the
	// stopped DevPod.
	off, err = m.DevPods.UpdateDevPod(ctx, ns, name, api.UpdateDevPodRequest{MaxRuntimeMinutes: ptr.To(-1)})
	if err != nil || off.MaxRuntimeMinutes != -1 {
		t.Fatalf("runtime off update = %+v, %v", off, err)
	}
	if got := reason(); got != stopRuntime {
		t.Fatalf("runtime off update resumed the DevPod: %q", got)
	}
	// Only an explicit start resumes it, and from then on no reap applies, however far past
	// the old one-minute limit the clock reads.
	if _, err := m.DevPods.StartDevPod(ctx, ns, name); err != nil {
		t.Fatal(err)
	}
	reap(start.Add(6 * time.Hour))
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
		created, err := m.DevPods.CreateDevPod(groupContext(t.Context()), "u-alice", api.CreateDevPodRequest{
			Name: "studio-" + strconv.Itoa(tc.request), Flavor: "cpu-small", Image: "pytorch-cpu", MaxRuntimeMinutes: tc.request,
		}, "")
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
		if _, err := m.DevPods.CreateDevPod(groupContext(ctx), u.Namespace, req, ""); err != nil {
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
	modelDeployments(client)
	m := New(client, nil, cfg)
	if err := m.Transfers.ConfigureData(db); err != nil {
		t.Fatal(err)
	}
	if err := db.SeedCatalog(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	created, err := m.DevPods.CreateDevPod(groupContext(ctx), u.Namespace, api.CreateDevPodRequest{
		Name: "studio", Flavor: "cpu-small", Image: "pytorch-cpu", OnIdle: "delete", IdleTimeoutMinutes: 1}, "")
	if err != nil {
		t.Fatal(err)
	}
	// The fake client leaves identities empty; events are keyed by the instance UID.
	deployments := client.AppsV1().Deployments(u.Namespace)
	d, err := deployments.Get(ctx, created.Name, meta.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	d.UID = types.UID(created.Name)
	if _, err := deployments.Update(ctx, d, meta.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	return client, m, u, created.LastActiveAt.Add(2 * time.Minute)
}

var deploymentResource = apps.SchemeGroupVersion.WithResource("deployments")

// modelDeployments lends the fake clientset the API server behavior an idle
// deletion depends on: every write moves the resource version and refuses a
// stale one, a DELETE refuses preconditions that no longer describe the
// instance, and a finalizer keeps a deleted object terminating.
func modelDeployments(client *fake.Clientset) {
	// stale reports whether the preconditions no longer describe the instance.
	stale := func(p *meta.Preconditions, d *apps.Deployment) bool {
		return p != nil && (p.UID != nil && *p.UID != d.UID || p.ResourceVersion != nil && *p.ResourceVersion != d.ResourceVersion)
	}
	conflict := func(name string) error {
		return apie.NewConflict(apps.Resource("deployments"), name, errors.New("resource version changed"))
	}
	next := func(d *apps.Deployment) {
		version, _ := strconv.Atoi(d.ResourceVersion)
		d.ResourceVersion = strconv.Itoa(version + 1)
	}
	client.PrependReactor("update", "deployments", func(action ktesting.Action) (bool, runtime.Object, error) {
		d := action.(ktesting.UpdateAction).GetObject().(*apps.Deployment)
		current, err := client.Tracker().Get(deploymentResource, d.Namespace, d.Name)
		if err != nil {
			return true, nil, err
		}
		if d.ResourceVersion != "" && d.ResourceVersion != current.(*apps.Deployment).ResourceVersion {
			return true, nil, conflict(d.Name)
		}
		next(d)
		return false, nil, nil
	})
	client.PrependReactor("delete", "deployments", func(action ktesting.Action) (bool, runtime.Object, error) {
		removal := action.(ktesting.DeleteAction)
		d, err := client.Tracker().Get(deploymentResource, removal.GetNamespace(), removal.GetName())
		if err != nil {
			return true, nil, err
		}
		deployment := d.(*apps.Deployment)
		if stale(removal.GetDeleteOptions().Preconditions, deployment) {
			return true, nil, conflict(deployment.Name)
		}
		if len(deployment.Finalizers) == 0 {
			return false, nil, nil
		}
		deployment.DeletionTimestamp = ptr.To(meta.Now())
		next(deployment)
		return true, deployment, client.Tracker().Update(deploymentResource, deployment, deployment.Namespace)
	})
}

// studioDeployment returns the DevPod studio as the API server stores it, whether
// or not it is terminating or deleted for idleness. It reads the tracker, so it
// is also safe inside a reactor, which must not re-enter the client.
func studioDeployment(t *testing.T, client *fake.Clientset, namespace string) *apps.Deployment {
	t.Helper()
	d, err := client.Tracker().Get(deploymentResource, namespace, "studio")
	if err != nil {
		t.Fatalf("studio is not stored: %v", err)
	}
	return d.(*apps.Deployment)
}

// replaceStudio puts a second, running DevPod under the name studio in place of
// the instance there, as a user does after the first one is gone. Unlike
// recreateStudio it writes the tracker directly, so it is safe inside a reactor.
func replaceStudio(t *testing.T, client *fake.Clientset, namespace, uid string) {
	t.Helper()
	stopped := studioDeployment(t, client, namespace)
	fresh := stopped.DeepCopy()
	fresh.UID, fresh.DeletionTimestamp, fresh.Finalizers = types.UID(uid), nil, nil
	version, _ := strconv.Atoi(stopped.ResourceVersion)
	fresh.ResourceVersion = strconv.Itoa(version + 1)
	fresh.Annotations = map[string]string{idleAction: api.DevPodIdleOff}
	fresh.Spec.Replicas = ptr.To(int32(1))
	if err := client.Tracker().Update(deploymentResource, fresh, namespace); err != nil {
		t.Fatal(err)
	}
}

// recreateStudio creates a second DevPod under the name studio, as a user does
// after the first one is gone, and gives it the instance UID uid. It is exempt
// from idle deletion, so only a deletion that went by the name could ever remove it.
func recreateStudio(t *testing.T, devPods *DevPods, namespace, uid string) {
	t.Helper()
	ctx := t.Context()
	created, err := devPods.CreateDevPod(groupContext(ctx), namespace, api.CreateDevPodRequest{
		Name: "studio", Flavor: "cpu-small", Image: "pytorch-cpu", OnIdle: api.DevPodIdleOff}, "")
	if err != nil {
		t.Fatal(err)
	}
	d, err := devPods.client.AppsV1().Deployments(namespace).Get(ctx, created.Name, meta.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	d.UID = types.UID(uid)
	if _, err := devPods.client.AppsV1().Deployments(namespace).Update(ctx, d, meta.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
}

func assertStudioGone(t *testing.T, client *fake.Clientset, namespace string) {
	t.Helper()
	if _, err := client.AppsV1().Deployments(namespace).Get(t.Context(), "studio", meta.GetOptions{}); !apie.IsNotFound(err) {
		t.Fatalf("studio is still served: %v", err)
	}
}

// assertStudioOwesEvent checks that the reaper has committed its idle deletion
// of studio and not collected the Deployment yet: it is stopped and still
// carries the marker of the devpod.idle_deleted event it owes.
func assertStudioOwesEvent(t *testing.T, client *fake.Clientset, namespace string) {
	t.Helper()
	d := studioDeployment(t, client, namespace)
	if devStopReason(d) != stopDeleted || ptr.Deref(d.Spec.Replicas, 1) != 0 || d.DeletionTimestamp != nil {
		t.Fatalf("studio is not stopped for its idle deletion: %+v", d.ObjectMeta)
	}
	if d.Annotations[devPodEventAnnotation] == "" {
		t.Fatalf("the stopped DevPod dropped the event it owes: %+v", d.Annotations)
	}
}

// assertStudioNotServed checks that a DevPod the reaper deleted for idleness is
// gone as far as its user is concerned: nothing finds, lists, wakes or changes it.
func assertStudioNotServed(t *testing.T, m *Services, namespace string) {
	t.Helper()
	ctx := t.Context()
	for _, attempt := range []struct {
		name    string
		attempt func() error
	}{
		{"get", func() error { _, err := m.DevPods.GetDevPod(ctx, namespace, "studio"); return err }},
		{"start", func() error { _, err := m.DevPods.StartDevPod(ctx, namespace, "studio"); return err }},
		{"stop", func() error { _, err := m.DevPods.StopDevPod(ctx, namespace, "studio"); return err }},
		{"update", func() error {
			_, err := m.DevPods.UpdateDevPod(ctx, namespace, "studio", api.UpdateDevPodRequest{OnIdle: api.DevPodIdleOff})
			return err
		}},
		{"open", func() error { _, _, err := m.DevPods.OpenDevPod(ctx, namespace, "studio", 0); return err }},
	} {
		if err := attempt.attempt(); !apie.IsNotFound(err) {
			t.Errorf("%s of a DevPod deleted for idleness = %v, want not found", attempt.name, err)
		}
	}
	if got, err := m.DevPods.ListDevPods(ctx, namespace); err != nil || len(got) != 0 {
		t.Errorf("DevPods deleted for idleness are listed: %+v, %v", got, err)
	}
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

func reopenStore(t *testing.T, dsn string) *store.Store {
	t.Helper()
	db, err := store.Open(t.Context(), "sqlite", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// loseIdleStop fails the first stop that commits an idle deletion as a lost
// connection would: the API server never applies it, and its outcome stays
// unknown to the leader.
func loseIdleStop(client *fake.Clientset) {
	lost := true
	client.PrependReactor("update", "deployments", func(action ktesting.Action) (bool, runtime.Object, error) {
		if d := action.(ktesting.UpdateAction).GetObject().(*apps.Deployment); devStopReason(d) != stopDeleted || !lost {
			return false, nil, nil
		}
		lost = false
		return true, nil, errors.New("connection lost")
	})
}

// loseStoreAtIdleStop lets the stop that commits an idle deletion land, then
// loses the store with the leader before the event is written.
func loseStoreAtIdleStop(client *fake.Clientset, db *store.Store) {
	client.PrependReactor("update", "deployments", func(action ktesting.Action) (bool, runtime.Object, error) {
		if devStopReason(action.(ktesting.UpdateAction).GetObject().(*apps.Deployment)) != stopDeleted {
			return false, nil, nil
		}
		return false, nil, db.Close()
	})
}

// loseIdleCollection fails the first removal of a Deployment as a lost
// connection would, without the API server applying it.
func loseIdleCollection(client *fake.Clientset) {
	lost := true
	client.PrependReactor("delete", "deployments", func(ktesting.Action) (bool, runtime.Object, error) {
		if !lost {
			return false, nil, nil
		}
		lost = false
		return true, nil, errors.New("connection lost")
	})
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

func TestDevPodIdleDeleteConflict(t *testing.T) {
	client, m, u, idleAt := newIdleDeleteDevPod(t, ":memory:")
	ctx := t.Context()
	// User activity moved the Deployment past the version the reaper listed, so
	// the API server refuses the stop that commits the deletion.
	refuse, listed := true, studioDeployment(t, client, u.Namespace).ResourceVersion
	client.PrependReactor("update", "deployments", func(action ktesting.Action) (bool, runtime.Object, error) {
		d := action.(ktesting.UpdateAction).GetObject().(*apps.Deployment)
		if !refuse || devStopReason(d) != stopDeleted {
			return false, nil, nil
		}
		// The commit is guarded by the version the reaper decided on and the
		// instance it decided about.
		if d.ResourceVersion != listed || d.UID != "studio" {
			t.Fatalf("idle delete commit = version %q of instance %q, want version %s of instance studio", d.ResourceVersion, d.UID, listed)
		}
		return true, nil, apie.NewConflict(apps.Resource("deployments"), "studio", errors.New("resource version changed"))
	})
	if err := m.DevPods.ReapIdleDevPods(ctx, idleAt); err != nil {
		t.Fatalf("a refused idle deletion is a reaper failure: %v", err)
	}
	if d := studioDeployment(t, client, u.Namespace); d.DeletionTimestamp != nil || devStopReason(d) != "" {
		t.Fatalf("a refused idle deletion touched the DevPod: %+v", d.ObjectMeta)
	}
	if kinds := tenantEventKinds(t, m.DevPods.dataStore, u.ID); len(kinds) != 0 {
		t.Fatalf("a refused idle deletion recorded %v", kinds)
	}
	refuse = false
	if err := m.DevPods.ReapIdleDevPods(ctx, idleAt); err != nil {
		t.Fatal(err)
	}
	assertStudioGone(t, client, u.Namespace)
	if kinds := tenantEventKinds(t, m.DevPods.dataStore, u.ID); !slices.Equal(kinds, []string{"devpod.idle_deleted"}) {
		t.Fatalf("events around the retried idle deletion = %v", kinds)
	}
}

func TestDevPodIdleDeleteKeepsEventThroughStoreOutage(t *testing.T) {
	dsn := filepath.Join(t.TempDir(), "events.db")
	client, m, u, idleAt := newIdleDeleteDevPod(t, dsn)
	ctx := t.Context()
	// The store goes away before the DevPod turns idle. The stop still takes the
	// DevPod from its user, and the stopped Deployment keeps the event it owes
	// until the store can take it: nothing is collected before that.
	if err := m.DevPods.dataStore.Close(); err != nil {
		t.Fatal(err)
	}
	if err := m.DevPods.ReapIdleDevPods(ctx, idleAt); err == nil {
		t.Fatal("the refused event write was not surfaced")
	}
	assertStudioOwesEvent(t, client, u.Namespace)
	assertStudioNotServed(t, m, u.Namespace)
	db := reopenStore(t, dsn)
	m.DevPods.dataStore = db
	if err := m.DevPods.ReapIdleDevPods(ctx, idleAt); err != nil {
		t.Fatal(err)
	}
	assertStudioGone(t, client, u.Namespace)
	if kinds := tenantEventKinds(t, db, u.ID); !slices.Equal(kinds, []string{"devpod.idle_deleted"}) {
		t.Fatalf("events once the store recovered = %v", kinds)
	}
}

func TestDevPodIdleDeleteFailsOver(t *testing.T) {
	for _, tc := range []struct {
		name string
		// lose fails the leader at one point of the deletion it started.
		lose func(client *fake.Clientset, db *store.Store)
		// stopped and recorded tell how far the lost leader got.
		stopped, recorded bool
		// stops is how many stops commit the deletion in all: only the leader
		// that lost one repeats it.
		stops int
	}{
		{name: "before its stop lands", lose: func(client *fake.Clientset, _ *store.Store) { loseIdleStop(client) }, stops: 2},
		{name: "after its stop", lose: loseStoreAtIdleStop, stopped: true, stops: 1},
		{name: "after its event", lose: func(client *fake.Clientset, _ *store.Store) { loseIdleCollection(client) }, stopped: true, recorded: true, stops: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dsn := filepath.Join(t.TempDir(), "events.db")
			client, m, u, idleAt := newIdleDeleteDevPod(t, dsn)
			ctx := t.Context()
			tc.lose(client, m.DevPods.dataStore)
			stops := 0
			client.PrependReactor("update", "deployments", func(action ktesting.Action) (bool, runtime.Object, error) {
				// The stop is the write that puts the idle deletion's marker on the DevPod.
				if d := action.(ktesting.UpdateAction).GetObject().(*apps.Deployment); devStopReason(d) == stopDeleted && d.Annotations[devPodEventAnnotation] != "" {
					stops++
				}
				return false, nil, nil
			})
			if err := m.DevPods.ReapIdleDevPods(ctx, idleAt); err == nil {
				t.Fatal("what the leader lost was not surfaced")
			}
			if tc.stopped {
				assertStudioOwesEvent(t, client, u.Namespace)
			} else if d := studioDeployment(t, client, u.Namespace); devStopReason(d) != "" {
				t.Fatalf("a stop that never landed left the DevPod stopped: %+v", d.ObjectMeta)
			}
			db := reopenStore(t, dsn)
			var want []string
			if tc.recorded {
				want = []string{"devpod.idle_deleted"}
			}
			if kinds := tenantEventKinds(t, db, u.ID); !slices.Equal(kinds, want) {
				t.Fatalf("events when the leader was lost = %v, want %v", kinds, want)
			}
			// Whichever replica leads finishes the deletion from what the cluster holds.
			if err := electLeader(t, client, m.DevPods.cfg, db).ReapIdleDevPods(ctx, idleAt); err != nil {
				t.Fatal(err)
			}
			assertStudioGone(t, client, u.Namespace)
			if stops != tc.stops {
				t.Fatalf("stops committing the idle deletion = %d, want %d", stops, tc.stops)
			}
			if kinds := tenantEventKinds(t, db, u.ID); !slices.Equal(kinds, []string{"devpod.idle_deleted"}) {
				t.Fatalf("events after the failover = %v", kinds)
			}
		})
	}
}

func TestDevPodIdleDeletedDevPodIsNotServed(t *testing.T) {
	dsn := filepath.Join(t.TempDir(), "events.db")
	client, m, u, idleAt := newIdleDeleteDevPod(t, dsn)
	ctx := t.Context()
	// The leader is lost after the reaper stopped the DevPod and before its event
	// was written: the stopped Deployment is all that remembers the event.
	loseStoreAtIdleStop(client, m.DevPods.dataStore)
	if err := m.DevPods.ReapIdleDevPods(ctx, idleAt); err == nil {
		t.Fatal("the refused event write was not surfaced")
	}
	assertStudioOwesEvent(t, client, u.Namespace)
	// The DevPod is deleted as far as its user is concerned.
	assertStudioNotServed(t, m, u.Namespace)
	// Nor is it anyone's to rewrite, a billing hold included.
	if err := m.Observer.ReconcileDevPodBilling(ctx, m.DevPods.dataStore, []string{u.Namespace}); err != nil {
		t.Fatal(err)
	}
	assertStudioOwesEvent(t, client, u.Namespace)
	// Its name stays taken until the deletion is complete.
	db := reopenStore(t, dsn)
	m.DevPods.dataStore = db
	if _, err := m.DevPods.CreateDevPod(groupContext(ctx), u.Namespace, api.CreateDevPodRequest{
		Name: "studio", Flavor: "cpu-small", Image: "pytorch-cpu"}, ""); !apie.IsAlreadyExists(err) {
		t.Fatalf("the name of a DevPod whose deletion is incomplete was reused: %v", err)
	}
	// A new leader writes the event from the Deployment, then collects it.
	leader := electLeader(t, client, m.DevPods.cfg, db)
	if err := leader.ReapIdleDevPods(ctx, idleAt); err != nil {
		t.Fatal(err)
	}
	assertStudioGone(t, client, u.Namespace)
	if kinds := tenantEventKinds(t, db, u.ID); !slices.Equal(kinds, []string{"devpod.idle_deleted"}) {
		t.Fatalf("events after the failover = %v", kinds)
	}
	// The user reuses the name: the finished deletion leaves nothing to replay.
	recreateStudio(t, leader, u.Namespace, "studio-2")
	if err := leader.ReapIdleDevPods(ctx, idleAt); err != nil {
		t.Fatal(err)
	}
	if d := studioDeployment(t, client, u.Namespace); d.UID != "studio-2" || d.DeletionTimestamp != nil || devStopReason(d) != "" {
		t.Fatalf("the recreated DevPod after a later pass = %+v", d.ObjectMeta)
	}
	if kinds := tenantEventKinds(t, db, u.ID); len(kinds) != 1 {
		t.Fatalf("a later pass changed the recorded events: %v", kinds)
	}
}

func TestDevPodIdleDeleteFailoverSparesActiveDevPod(t *testing.T) {
	client, m, u, idleAt := newIdleDeleteDevPod(t, ":memory:")
	ctx := t.Context()
	// The leader is lost with its stop in flight; the API server never applies it.
	loseIdleStop(client)
	if err := m.DevPods.ReapIdleDevPods(ctx, idleAt); err == nil {
		t.Fatal("the lost stop was not surfaced")
	}
	// The user resumes the DevPod while no leader holds its deletion.
	d := studioDeployment(t, client, u.Namespace)
	touchDevPod(d, idleAt)
	if _, err := client.AppsV1().Deployments(u.Namespace).Update(ctx, d, meta.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	// A new leader decides for itself, and a DevPod in use is not idle.
	if err := electLeader(t, client, m.DevPods.cfg, m.DevPods.dataStore).ReapIdleDevPods(ctx, idleAt); err != nil {
		t.Fatal(err)
	}
	if d := studioDeployment(t, client, u.Namespace); d.DeletionTimestamp != nil || devStopReason(d) != "" {
		t.Fatalf("the new leader did not spare the resumed DevPod: %+v", d.ObjectMeta)
	}
	if kinds := tenantEventKinds(t, m.DevPods.dataStore, u.ID); len(kinds) != 0 {
		t.Fatalf("an idle deletion that never landed recorded %v", kinds)
	}
	// The user later removes the DevPod: nothing is owed, so no leader reports
	// the removal as an idle deletion.
	if err := m.DevPods.DeleteDevPod(ctx, u.Namespace, "studio", ""); err != nil {
		t.Fatal(err)
	}
	if err := electLeader(t, client, m.DevPods.cfg, m.DevPods.dataStore).ReapIdleDevPods(ctx, idleAt); err != nil {
		t.Fatal(err)
	}
	if kinds := tenantEventKinds(t, m.DevPods.dataStore, u.ID); len(kinds) != 0 {
		t.Fatalf("a user removal of a spared DevPod recorded %v", kinds)
	}
}

func TestDevPodIdleDeleteNotAttributedToOtherRemoval(t *testing.T) {
	for _, tc := range []struct {
		name string
		// The user's removal is still held up by a finalizer of its own.
		terminating bool
		// The user reuses the name before a new leader runs.
		reused bool
	}{{name: "removed DevPod"}, {name: "terminating DevPod", terminating: true}, {name: "removed and recreated DevPod", reused: true}} {
		t.Run(tc.name, func(t *testing.T) {
			client, m, u, idleAt := newIdleDeleteDevPod(t, ":memory:")
			ctx := t.Context()
			// The leader is lost with its idle deletion in flight, before the API
			// server applies the stop that would commit it.
			loseIdleStop(client)
			if err := m.DevPods.ReapIdleDevPods(ctx, idleAt); err == nil {
				t.Fatal("the lost leader was not surfaced")
			}
			// The user removes the idle DevPod while no leader holds its deletion.
			if tc.terminating {
				d := studioDeployment(t, client, u.Namespace)
				d.Finalizers = append(d.Finalizers, "example.com/hold")
				if _, err := client.AppsV1().Deployments(u.Namespace).Update(ctx, d, meta.UpdateOptions{}); err != nil {
					t.Fatal(err)
				}
			}
			if err := m.DevPods.DeleteDevPod(ctx, u.Namespace, "studio", ""); err != nil {
				t.Fatal(err)
			}
			if tc.reused {
				recreateStudio(t, m.DevPods, u.Namespace, "studio-2")
			}
			if err := electLeader(t, client, m.DevPods.cfg, m.DevPods.dataStore).ReapIdleDevPods(ctx, idleAt); err != nil {
				t.Fatal(err)
			}
			switch {
			case tc.reused:
				if d := studioDeployment(t, client, u.Namespace); d.UID != "studio-2" || d.DeletionTimestamp != nil || devStopReason(d) != "" {
					t.Fatalf("the recreated DevPod after the new leader = %+v", d.ObjectMeta)
				}
			case tc.terminating:
				// Still the user's removal alone.
				if d := studioDeployment(t, client, u.Namespace); d.DeletionTimestamp == nil ||
					!slices.Equal(d.Finalizers, []string{"example.com/hold"}) || devStopReason(d) == stopDeleted {
					t.Fatalf("the user's terminating DevPod after the new leader = %+v", d.ObjectMeta)
				}
			default:
				assertStudioGone(t, client, u.Namespace)
			}
			if kinds := tenantEventKinds(t, m.DevPods.dataStore, u.ID); len(kinds) != 0 {
				t.Fatalf("the user's removal was recorded as %v", kinds)
			}
		})
	}
}

func TestDevPodIdleDeleteRecordedOnlyAfterItsStop(t *testing.T) {
	for _, tc := range []struct {
		name string
		// stopped: the removal from outside the API lands after the reaper's stop
		// has taken the DevPod from its user, so the idle deletion stands.
		stopped bool
	}{
		{name: "removed before the stop"},
		{name: "removed after the stop", stopped: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client, m, u, idleAt := newIdleDeleteDevPod(t, ":memory:")
			ctx := t.Context()
			// An administrator removes the Deployment with kubectl while the
			// reaper is deleting the DevPod for idleness.
			client.PrependReactor("update", "deployments", func(action ktesting.Action) (bool, runtime.Object, error) {
				d := action.(ktesting.UpdateAction).GetObject().(*apps.Deployment)
				if devStopReason(d) != stopDeleted {
					return false, nil, nil
				}
				if err := client.Tracker().Delete(deploymentResource, u.Namespace, "studio"); err != nil {
					return true, nil, err
				}
				if !tc.stopped {
					// The removal came first: there is no DevPod left to stop.
					return true, nil, apie.NewNotFound(apps.Resource("deployments"), "studio")
				}
				// The API server applied the stop; the removal took the stopped Deployment.
				version, _ := strconv.Atoi(d.ResourceVersion)
				d.ResourceVersion = strconv.Itoa(version + 1)
				return true, d, nil
			})
			if err := m.DevPods.ReapIdleDevPods(ctx, idleAt); err != nil {
				t.Fatalf("a DevPod removed from outside the API is a reaper failure: %v", err)
			}
			assertStudioGone(t, client, u.Namespace)
			var want []string
			if tc.stopped {
				// The stop established the deletion, so the removal only collected it.
				want = []string{"devpod.idle_deleted"}
			}
			if kinds := tenantEventKinds(t, m.DevPods.dataStore, u.ID); !slices.Equal(kinds, want) {
				t.Fatalf("events around a removal from outside the API = %v, want %v", kinds, want)
			}
		})
	}
}

func TestDevPodIdleDeleteCollectsOnlyItsInstance(t *testing.T) {
	client, m, u, idleAt := newIdleDeleteDevPod(t, ":memory:")
	ctx := t.Context()
	// The instance the reaper stopped is removed and its name reused before the
	// stopped Deployment is collected.
	replaced := false
	client.PrependReactor("delete", "deployments", func(ktesting.Action) (bool, runtime.Object, error) {
		if replaced {
			return false, nil, nil
		}
		replaced = true
		replaceStudio(t, client, u.Namespace, "studio-2")
		return false, nil, nil
	})
	if err := m.DevPods.ReapIdleDevPods(ctx, idleAt); err != nil {
		t.Fatal(err)
	}
	// The collection goes by the instance, never by whoever holds its name.
	if d := studioDeployment(t, client, u.Namespace); d.UID != "studio-2" || d.DeletionTimestamp != nil || devStopReason(d) != "" {
		t.Fatalf("the recreated DevPod after the collection = %+v", d.ObjectMeta)
	}
	// The stopped instance still gets the event its stop established.
	if kinds := tenantEventKinds(t, m.DevPods.dataStore, u.ID); !slices.Equal(kinds, []string{"devpod.idle_deleted"}) {
		t.Fatalf("events around a reused name = %v", kinds)
	}
	if err := m.DevPods.ReapIdleDevPods(ctx, idleAt); err != nil {
		t.Fatal(err)
	}
	if kinds := tenantEventKinds(t, m.DevPods.dataStore, u.ID); len(kinds) != 1 {
		t.Fatalf("a later pass changed the recorded events: %v", kinds)
	}
}

func TestDevPodDeleteSupersedesIdleDeletion(t *testing.T) {
	client, m, u, idleAt := newIdleDeleteDevPod(t, ":memory:")
	ctx := t.Context()
	// The leader is lost with its idle deletion in flight; the stop that would
	// commit it never lands.
	loseIdleStop(client)
	if err := m.DevPods.ReapIdleDevPods(ctx, idleAt); err == nil {
		t.Fatal("the lost leader was not surfaced")
	}
	// The user removes the DevPod for good: an idle deletion that never committed
	// neither holds the removal back nor is reported by a later leader.
	if err := m.DevPods.DeleteDevPod(ctx, u.Namespace, "studio", ""); err != nil {
		t.Fatal(err)
	}
	assertStudioGone(t, client, u.Namespace)
	if err := electLeader(t, client, m.DevPods.cfg, m.DevPods.dataStore).ReapIdleDevPods(ctx, idleAt); err != nil {
		t.Fatal(err)
	}
	if kinds := tenantEventKinds(t, m.DevPods.dataStore, u.ID); len(kinds) != 0 {
		t.Fatalf("the explicit removal was recorded as %v", kinds)
	}
}

func TestDevPodDeleteCollectsIdleDeletedDevPod(t *testing.T) {
	dsn := filepath.Join(t.TempDir(), "events.db")
	client, m, u, idleAt := newIdleDeleteDevPod(t, dsn)
	ctx := t.Context()
	// The leader is lost after the reaper stopped the DevPod and before its event
	// was written.
	loseStoreAtIdleStop(client, m.DevPods.dataStore)
	if err := m.DevPods.ReapIdleDevPods(ctx, idleAt); err == nil {
		t.Fatal("the refused event write was not surfaced")
	}
	assertStudioOwesEvent(t, client, u.Namespace)
	// A removal that cannot write the event is refused: the stopped Deployment
	// keeps it for the store.
	if err := m.DevPods.DeleteDevPod(ctx, u.Namespace, "studio", ""); err == nil {
		t.Fatal("the explicit removal dropped the event it owed")
	}
	assertStudioOwesEvent(t, client, u.Namespace)
	// The user's removal is the garbage collection of the idle deletion the stop
	// established: it writes the event first and removes the DevPod at once.
	db := reopenStore(t, dsn)
	m.DevPods.dataStore = db
	if err := m.DevPods.DeleteDevPod(ctx, u.Namespace, "studio", ""); err != nil {
		t.Fatal(err)
	}
	assertStudioGone(t, client, u.Namespace)
	if kinds := tenantEventKinds(t, db, u.ID); !slices.Equal(kinds, []string{"devpod.idle_deleted"}) {
		t.Fatalf("events after the explicit removal = %v", kinds)
	}
	// Nothing is left for a later leader to report or collect.
	if err := electLeader(t, client, m.DevPods.cfg, db).ReapIdleDevPods(ctx, idleAt); err != nil {
		t.Fatal(err)
	}
	if kinds := tenantEventKinds(t, db, u.ID); len(kinds) != 1 {
		t.Fatalf("a later leader changed the recorded events: %v", kinds)
	}
}

func TestDevPodDeleteOvertakenByIdleDeletion(t *testing.T) {
	client, m, u, _ := newIdleDeleteDevPod(t, ":memory:")
	ctx := t.Context()
	// The reaper commits its idle deletion between the removal's read and the
	// removal itself, as when both race for the same idle DevPod.
	overtaken := true
	client.PrependReactor("delete", "deployments", func(ktesting.Action) (bool, runtime.Object, error) {
		if !overtaken {
			return false, nil, nil
		}
		overtaken = false
		// The removal read the DevPod before the reaper stopped it; the API server
		// applies the stop before the removal.
		d := studioDeployment(t, client, u.Namespace)
		if devStopReason(d) != "" {
			t.Fatalf("the DevPod was already stopped when the removal arrived: %+v", d.ObjectMeta)
		}
		markDevPodStop(d, stopDeleted)
		version, _ := strconv.Atoi(d.ResourceVersion)
		d.ResourceVersion = strconv.Itoa(version + 1)
		if err := client.Tracker().Update(deploymentResource, d, u.Namespace); err != nil {
			return true, nil, err
		}
		return false, nil, nil
	})
	if err := m.DevPods.DeleteDevPod(ctx, u.Namespace, "studio", ""); err != nil {
		t.Fatal(err)
	}
	assertStudioGone(t, client, u.Namespace)
	// The removal found the DevPod already deleted for idleness and finished that
	// deletion instead of removing an instance whose event was still owed.
	if kinds := tenantEventKinds(t, m.DevPods.dataStore, u.ID); !slices.Equal(kinds, []string{"devpod.idle_deleted"}) {
		t.Fatalf("events after the removal that lost the race = %v", kinds)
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
	created, err := m.DevPods.CreateDevPod(groupContext(ctx), ns, api.CreateDevPodRequest{
		Name: "studio", Flavor: "cpu-small", Image: "pytorch-cpu", Ports: []int{8888}, IdleTimeoutMinutes: 100}, "")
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
