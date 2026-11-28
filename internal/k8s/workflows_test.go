package k8s

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	core "k8s.io/api/core/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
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
	if _, err := m.SubmitWorkflow(ctx, "u-alice", nil, git, "test-token"); err != nil {
		t.Fatal(err)
	}
	obj, err := dyn.Resource(Workflows).Namespace("u-alice").Get(ctx, "analysis", meta.GetOptions{})
	if err != nil || obj.GetNamespace() != "u-alice" || obj.GetLabels()[managedLabel] != managedValue {
		t.Fatalf("workflow metadata = %+v, %v", obj, err)
	}
	podLabels, _, _ := unstructured.NestedStringMap(obj.Object, "spec", "podMetadata", "labels")
	if podLabels[queueLabel] != cfg.Tenant.DefaultLocalQueue {
		t.Fatalf("pod queue labels = %v", podLabels)
	}
	templates, _, _ := unstructured.NestedSlice(obj.Object, "spec", "templates")
	template := templates[0].(map[string]any)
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
			_, err := m.SubmitWorkflow(context.Background(), "u-alice", nil,
				api.SubmitWorkflowRequest{ManifestYAML: tc.manifest, Flavor: "cpu-small"}, "")
			var detail api.Error
			if !errors.As(err, &detail) || detail.Code != "INVALID_ARGUMENT" {
				t.Fatalf("submission = %v", err)
			}
		})
	}
}
