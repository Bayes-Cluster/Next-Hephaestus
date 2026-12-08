package k8s

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/tenant"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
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
	"k8s.io/client-go/tools/cache"
	"k8s.io/utils/ptr"
)

const workflowManifestFixture = `apiVersion: argoproj.io/v1alpha1
kind: Workflow
metadata:
  name: analysis
  namespace: u-other
spec:
  entrypoint: train
  templates:
    - name: train
      container:
        image: pytorch-cpu
        command: ["true"]
`

func TestWorkflowAggregatesVolumesAndPreservesAllInitContainers(t *testing.T) {
	var volumes []core.Volume
	for _, name := range []string{"cache", "scratch"} {
		template := map[string]any{}
		pod := core.PodSpec{
			InitContainers: []core.Container{{Name: "git-clone"}, {Name: "prefetch"}},
			Volumes:        []core.Volume{{Name: "shared"}, {Name: name}},
		}
		var err error
		volumes, err = appendWorkflowStorage(template, volumes, pod)
		if err != nil {
			t.Fatal(err)
		}
		inits, _, err := unstructured.NestedSlice(template, "initContainers")
		if err != nil || len(inits) != 2 || inits[0].(map[string]any)["name"] != "git-clone" || inits[1].(map[string]any)["name"] != "prefetch" {
			t.Fatalf("init containers = %v, %v", inits, err)
		}
	}
	if len(volumes) != 3 || volumes[0].Name != "shared" || volumes[1].Name != "cache" || volumes[2].Name != "scratch" {
		t.Fatalf("workflow volumes = %v", volumes)
	}
}

func TestSubmitWorkflowKeepsDistinctStepMounts(t *testing.T) {
	cfg, err := config.Load("../../configs/server.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	dyn := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme())
	m := New(fake.NewSimpleClientset(), dyn, cfg)
	ctx, ns := t.Context(), "u-alice"
	for _, name := range []string{"first", "second"} {
		if _, err := m.Storage.CreateVolume(ctx, ns, api.CreateVolumeRequest{Name: name, Size: "1Gi"}); err != nil {
			t.Fatal(err)
		}
	}
	_, err = m.WorkflowService.SubmitWorkflow(groupContext(ctx), ns, api.SubmitWorkflowRequest{
		Name: "pipeline", Image: "pytorch-cpu",
		WorkloadStorage: api.WorkloadStorage{MountWorkspace: ptr.To(false)},
		Steps: []api.WorkflowStep{
			{Name: "train", Command: []string{"true"}, Mounts: []api.MountSpec{{Type: "vol", Name: "first", MountPath: "/train"}}},
			{Name: "evaluate", Command: []string{"true"}, Mounts: []api.MountSpec{{Type: "vol", Name: "second", MountPath: "/evaluate"}}},
		},
	}, "")
	if err != nil {
		t.Fatal(err)
	}
	obj, err := dyn.Resource(Workflows).Namespace(ns).Get(ctx, "pipeline", meta.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	volumes, _, _ := unstructured.NestedSlice(obj.Object, "spec", "volumes")
	if len(volumes) != 2 {
		t.Fatalf("workflow volumes = %v", volumes)
	}
	templates, _, _ := unstructured.NestedSlice(obj.Object, "spec", "templates")
	for i, target := range []string{"/train", "/evaluate"} {
		template := templates[i].(map[string]any)
		mounts, _, _ := unstructured.NestedSlice(template, "container", "volumeMounts")
		if len(mounts) != 1 || mounts[0].(map[string]any)["mountPath"] != target {
			t.Fatalf("step %d mounts = %v", i, mounts)
		}
		mount := mounts[0].(map[string]any)
		volume := volumes[i].(map[string]any)
		claim, _, _ := unstructured.NestedString(volume, "persistentVolumeClaim", "claimName")
		if mount["name"] != volume["name"] || claim != []string{"first", "second"}[i] {
			t.Fatalf("mount %v references volume %v", mount, volume)
		}
	}
}

func TestSubmitWorkflowControlsPodAndNamespace(t *testing.T) {
	cfg, err := config.Load("../../configs/server.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	fakeK8s := fake.NewSimpleClientset()
	dyn := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme())
	m := New(fakeK8s, dyn, cfg)
	ctx := context.Background()
	git := api.SubmitWorkflowRequest{ManifestYAML: workflowManifestFixture, Flavor: "cpu-small", Datasets: []string{"demo-data"},
		RepoURL: cfg.Auth.IssuerURL + "/team/repo", Commit: strings.Repeat("a", 40), Patch: "test patch"}
	if _, err := m.WorkflowService.SubmitWorkflow(groupContext(ctx), "u-alice", git, "test-token"); err != nil {
		t.Fatal(err)
	}
	obj, err := dyn.Resource(Workflows).Namespace("u-alice").Get(ctx, "analysis", meta.GetOptions{})
	if err != nil || obj.GetNamespace() != "u-alice" || obj.GetLabels()[managedLabel] != managedValue {
		t.Fatalf("workflow metadata = %+v, %v", obj, err)
	}
	podLabels, _, _ := unstructured.NestedStringMap(obj.Object, "spec", "podMetadata", "labels")
	if podLabels[queueLabel] != config.QueueName("lab") || podLabels[groupLabel] != "lab" || obj.GetLabels()[groupLabel] != "lab" {
		t.Fatalf("pod queue labels = %v, workflow labels = %v", podLabels, obj.GetLabels())
	}
	templates, _, _ := unstructured.NestedSlice(obj.Object, "spec", "templates")
	template := templates[0].(map[string]any)
	inits, _, _ := unstructured.NestedSlice(template, "initContainers")
	if len(inits) == 0 {
		t.Fatal("workflow is missing the Git clone init container")
	}
	clone, _, _ := unstructured.NestedStringSlice(inits[0].(map[string]any), "command")
	if len(clone) < 5 || clone[4] != cfg.Git.InternalCloneURL+"/team/repo" {
		t.Fatalf("workflow clone command = %v", clone)
	}
	var podPatch core.PodSpec
	if err := json.Unmarshal([]byte(template["podSpecPatch"].(string)), &podPatch); err != nil {
		t.Fatal(err)
	}
	if ptr.Deref(podPatch.AutomountServiceAccountToken, true) || podPatch.HostNetwork || podPatch.HostPID ||
		len(podPatch.Containers) != 1 || podPatch.Containers[0].Name != "wait" ||
		len(podPatch.Volumes) != 1 || podPatch.Volumes[0].Projected == nil {
		t.Fatalf("executor pod patch = %+v", podPatch)
	}
	var main core.Container
	raw := template["container"].(map[string]any)
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(raw, &main); err != nil {
		t.Fatal(err)
	}
	if main.SecurityContext == nil || ptr.Deref(main.SecurityContext.Privileged, true) ||
		ptr.Deref(main.SecurityContext.AllowPrivilegeEscalation, true) || len(main.VolumeMounts) != 3 ||
		!main.VolumeMounts[2].ReadOnly || main.VolumeMounts[2].MountPath != "/data/demo-data" {
		t.Fatalf("unsafe workflow container = %+v", main)
	}
	if !slices.Contains(main.Env, core.EnvVar{Name: "UV_CACHE_DIR", Value: "/workspace/.cache/uv"}) ||
		!slices.Contains(main.VolumeMounts, core.VolumeMount{Name: "workspace", MountPath: "/workspace"}) {
		t.Errorf("main container is missing the workspace or cache settings: %+v", main)
	}
	volumes, _, _ := unstructured.NestedSlice(obj.Object, "spec", "volumes")
	claims := map[string]bool{}
	for _, v := range volumes {
		claim, found, _ := unstructured.NestedString(v.(map[string]any), "persistentVolumeClaim", "claimName")
		if found {
			readOnly, _, _ := unstructured.NestedBool(v.(map[string]any), "persistentVolumeClaim", "readOnly")
			claims[claim] = readOnly
		}
	}
	if readOnly, found := claims["workspace-pvc"]; !found || readOnly || !claims["dataset-demo-data"] {
		t.Errorf("workflow PVC access = %v, want writable workspace and read-only dataset", claims)
	}
	secrets, err := fakeK8s.CoreV1().Secrets("u-alice").List(ctx, meta.ListOptions{})
	if err != nil || len(secrets.Items) != 1 || len(secrets.Items[0].OwnerReferences) != 1 ||
		secrets.Items[0].OwnerReferences[0].Name != "analysis" {
		t.Fatalf("expected one owned Git input secret, got %d, %v", len(secrets.Items), err)
	}
	suspend, _, _ := unstructured.NestedBool(obj.Object, "spec", "suspend")
	if suspend {
		t.Fatal("workflow remained suspended after Git inputs were installed")
	}
}

func TestTerminateWorkflowRetry(t *testing.T) {
	for _, tc := range []struct {
		name         string
		uid          types.UID
		phase        string
		wantShutdown string
		wantCode     string
	}{
		{name: "status update", uid: "original", phase: "Running", wantShutdown: "Terminate"},
		{name: "workflow completed", uid: "original", phase: "Succeeded", wantCode: "CONFLICT"},
		{name: "same name replacement", uid: "replacement", phase: "Running", wantCode: "NOT_FOUND"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			obj := &unstructured.Unstructured{Object: map[string]any{"apiVersion": workflowVersion, "kind": "Workflow"}}
			obj.SetName("pipe")
			obj.SetNamespace("u-alice")
			obj.SetUID("original")
			obj.SetResourceVersion("1")
			obj.SetLabels(map[string]string{managedLabel: managedValue})
			dyn := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), obj)
			dyn.PrependReactor("update", "workflows", func(action ktesting.Action) (bool, runtime.Object, error) {
				if action.(ktesting.UpdateAction).GetObject().(*unstructured.Unstructured).GetResourceVersion() == "2" {
					return false, nil, nil
				}
				current := obj.DeepCopy()
				current.SetUID(tc.uid)
				current.SetResourceVersion("2")
				current.Object["status"] = map[string]any{"phase": tc.phase}
				if err := dyn.Tracker().Update(Workflows, current, "u-alice"); err != nil {
					t.Fatal(err)
				}
				return true, nil, apie.NewConflict(Workflows.GroupResource(), "pipe", errors.New("resource version changed"))
			})
			manager := New(fake.NewSimpleClientset(), dyn, nil)
			err := manager.WorkflowService.TerminateWorkflow(ctx, "u-alice", "pipe")
			var detail api.Error
			switch tc.wantCode {
			case "NOT_FOUND":
				if !apie.IsNotFound(err) {
					t.Fatalf("terminate error = %v, want not found", err)
				}
			case "CONFLICT":
				if !errors.As(err, &detail) || detail.Code != tc.wantCode {
					t.Fatalf("terminate error = %v, want conflict", err)
				}
			default:
				if err != nil {
					t.Fatal(err)
				}
			}
			current, err := dyn.Resource(Workflows).Namespace("u-alice").Get(ctx, "pipe", meta.GetOptions{})
			if err != nil {
				t.Fatal(err)
			}
			shutdown, _, _ := unstructured.NestedString(current.Object, "spec", "shutdown")
			phase, _, _ := unstructured.NestedString(current.Object, "status", "phase")
			if shutdown != tc.wantShutdown || current.GetUID() != tc.uid || phase != tc.phase {
				t.Errorf("workflow UID, phase, shutdown = %q, %q, %q, want %q, %q, %q",
					current.GetUID(), phase, shutdown, tc.uid, tc.phase, tc.wantShutdown)
			}
		})
	}
}

func TestWorkflowRejectsUntrustedPodAndControllerFields(t *testing.T) {
	cfg, err := config.Load("../../configs/server.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	m := New(fake.NewSimpleClientset(), dynamicfake.NewSimpleDynamicClient(runtime.NewScheme()), cfg)
	for _, tc := range []struct{ name, manifest string }{
		{"host network", strings.Replace(workflowManifestFixture, "spec:", "spec:\n  hostNetwork: true", 1)},
		{"host PID", strings.Replace(workflowManifestFixture, "spec:", "spec:\n  hostPID: true", 1)},
		{"host path", strings.Replace(workflowManifestFixture, "spec:", "spec:\n  volumes: [{hostPath: {path: /}}]", 1)},
		{"privileged", strings.Replace(workflowManifestFixture, "image: pytorch-cpu", "image: pytorch-cpu\n        securityContext: {privileged: true}", 1)},
		{"pod patch", strings.Replace(workflowManifestFixture, "spec:", "spec:\n  podSpecPatch: '{\"hostIPC\":true}'", 1)},
		{"arbitrary image", strings.Replace(workflowManifestFixture, "pytorch-cpu", "registry.example.com/private:latest", 1)},
		{"extra document", workflowManifestFixture + "---\nkind: Pod\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := m.WorkflowService.SubmitWorkflow(groupContext(context.Background()), "u-alice",
				api.SubmitWorkflowRequest{ManifestYAML: tc.manifest, Flavor: "cpu-small"}, "")
			var detail api.Error
			if !errors.As(err, &detail) || detail.Code != "INVALID_ARGUMENT" {
				t.Fatalf("submission = %v", err)
			}
		})
	}
}

// The submission sets the shared finished-workload retention on the Workflow itself. The UID
// extraction is asserted in TestWorkflowReadsServeFromTheInformer, where the fake carries one.
func TestSubmitWorkflowSetsTTL(t *testing.T) {
	cfg, err := config.Load("../../configs/server.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Workload.FinishedTTLSeconds <= 0 {
		t.Fatalf("example config has no finished TTL: %d", cfg.Workload.FinishedTTLSeconds)
	}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		Workflows: "WorkflowList",
	})
	m := New(fake.NewSimpleClientset(), dyn, cfg)
	ctx := groupContext(context.Background())
	info, err := m.WorkflowService.SubmitWorkflow(ctx, "u-alice", api.SubmitWorkflowRequest{
		Name: "ttl", Image: "pytorch-cpu", WorkloadStorage: api.WorkloadStorage{MountWorkspace: ptr.To(false)},
		Steps: []api.WorkflowStep{{Name: "run", Command: []string{"true"}}},
	}, "")
	if err != nil {
		t.Fatal(err)
	}
	obj, err := dyn.Resource(Workflows).Namespace("u-alice").Get(ctx, "ttl", meta.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	seconds, found, _ := unstructured.NestedInt64(obj.Object, "spec", "ttlStrategy", "secondsAfterCompletion")
	if !found || seconds != int64(cfg.Workload.FinishedTTLSeconds) {
		t.Fatalf("ttlStrategy = %d, found %v, want %d", seconds, found, cfg.Workload.FinishedTTLSeconds)
	}
	if info.Name != "ttl" {
		t.Fatalf("submitted name = %q", info.Name)
	}
}

// Get and List read the registered Workflows informer: a read still answers through the cache
// after the object disappears behind it, until the watch delivers the removal.
func TestWorkflowReadsServeFromTheInformer(t *testing.T) {
	cfg, err := config.Load("../../configs/server.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	wf := sweepWorkflow("cached", "wf-cached", time.Minute, false, false)
	// The cache setup probes every workload GVR the cluster answers, so all of them need list kinds.
	listKinds := map[schema.GroupVersionResource]string{Workflows: "WorkflowList", JobSets: "JobSetList"}
	listKinds[tenant.KueueResource(cfg.Tenant.KueueAPIVersion, "workloads")] = "WorkloadList"
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), listKinds, wf)
	m := New(fake.NewSimpleClientset(), dyn, cfg)
	if err := m.Observer.ConfigureWorkloadCache(t.Context()); err != nil {
		t.Fatal(err)
	}
	m.Observer.StartWorkloadCache(t.Context())
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if !cache.WaitForCacheSync(ctx.Done(), m.Observer.workloadCache.resources[Workflows].HasSynced) {
		t.Fatal("workflow cache did not sync")
	}
	info, err := m.WorkflowService.GetWorkflow(ctx, "u-alice", "cached")
	if err != nil || info.UID != "wf-cached" {
		t.Fatalf("cached get = %+v, %v", info, err)
	}
	list, err := m.WorkflowService.ListWorkflows(ctx, "u-alice")
	if err != nil || len(list) != 1 || list[0].UID != "wf-cached" {
		t.Fatalf("cached list = %+v, %v", list, err)
	}
	// A phantom object that only the informer's store knows proves the reads are cache-first.
	phantom := sweepWorkflow("phantom", "wf-phantom", time.Minute, false, false)
	if err := m.Observer.workloadCache.resources[Workflows].GetStore().Add(phantom); err != nil {
		t.Fatal(err)
	}
	info, err = m.WorkflowService.GetWorkflow(ctx, "u-alice", "phantom")
	if err != nil || info.UID != "wf-phantom" {
		t.Fatalf("phantom get = %+v, %v", info, err)
	}
	list, err = m.WorkflowService.ListWorkflows(ctx, "u-alice")
	if err != nil || len(list) != 2 || !slices.ContainsFunc(list, func(w api.WorkflowInfo) bool { return w.UID == "wf-phantom" }) {
		t.Fatalf("list with a cache-only object = %+v, %v", list, err)
	}
}

// A terminate that races an Argo status write retries through the informer: every attempt must
// read its own copy, or the first attempt's in-place mutation makes the retry see the
// termination as already requested and answer success without the API ever taking it.
func TestTerminateWorkflowRetriesThroughTheInformer(t *testing.T) {
	cfg, err := config.Load("../../configs/server.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	wf := sweepWorkflow("term", "wf-term", time.Minute, false, false)
	wf.Object["status"] = map[string]any{"phase": "Running"}
	listKinds := map[schema.GroupVersionResource]string{Workflows: "WorkflowList", JobSets: "JobSetList"}
	listKinds[tenant.KueueResource(cfg.Tenant.KueueAPIVersion, "workloads")] = "WorkloadList"
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), listKinds, wf)
	updates := 0
	dyn.PrependReactor("update", "workflows", func(action ktesting.Action) (bool, runtime.Object, error) {
		updates++
		if updates == 1 {
			return true, nil, apie.NewConflict(Workflows.GroupResource(), "term", errors.New("resource version changed"))
		}
		return false, nil, nil
	})
	m := New(fake.NewSimpleClientset(), dyn, cfg)
	if err := m.Observer.ConfigureWorkloadCache(t.Context()); err != nil {
		t.Fatal(err)
	}
	m.Observer.StartWorkloadCache(t.Context())
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if !cache.WaitForCacheSync(ctx.Done(), m.Observer.workloadCache.resources[Workflows].HasSynced) {
		t.Fatal("workflow cache did not sync")
	}
	if err := m.WorkflowService.TerminateWorkflow(ctx, "u-alice", "term"); err != nil {
		t.Fatal(err)
	}
	// One conflict plus the retry that carried the shutdown to the API.
	if updates != 2 {
		t.Fatalf("terminate updates = %d, want the conflict and the retry", updates)
	}
	obj, err := dyn.Resource(Workflows).Namespace("u-alice").Get(ctx, "term", meta.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if shutdown, _, _ := unstructured.NestedString(obj.Object, "spec", "shutdown"); shutdown != "Terminate" {
		t.Fatalf("workflow shutdown = %q, want Terminate", shutdown)
	}
}
