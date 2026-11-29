package k8s

import (
	"context"
	"strings"
	"testing"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	batch "k8s.io/api/batch/v1"
	core "k8s.io/api/core/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
	ktesting "k8s.io/client-go/testing"
	"k8s.io/utils/ptr"
)

func TestSubmitCPUAndPyTorch(t *testing.T) {
	ctx := context.Background()
	cfg, err := config.Load("../../configs/server.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Flavors = append(cfg.Flavors, api.FlavorInfo{Name: "vgpu", LocalQueue: "gpu", CPU: "4", Memory: "16Gi", GPU: 1, GPUMemMiB: 8192, GPUCores: 25, SupportedKinds: []string{api.KindPyTorch}})
	client := fake.NewSimpleClientset()
	client.PrependReactor("create", "jobs", func(action ktesting.Action) (bool, runtime.Object, error) {
		action.(ktesting.CreateAction).GetObject().(*batch.Job).UID = "job-uid"
		return false, nil, nil
	})
	dyn := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme())
	m := New(client, dyn, cfg)
	req := api.SubmitJobRequest{Name: "cpu", Kind: "job", Flavor: "cpu-small", Image: "pytorch-cpu", Command: []string{"python", "train.py"}, Datasets: []string{"demo-data"},
		Git: api.GitContext{RepoURL: "http://gitea.hephaestus-system.svc.cluster.local:3000/alice/demo.git", CommitSHA: strings.Repeat("a", 40), Patch: "a patch"}}
	if _, err := m.SubmitJob(ctx, "u-alice", nil, req, "oauth-token"); err != nil {
		t.Fatal(err)
	}
	job, err := client.BatchV1().Jobs("u-alice").Get(ctx, "cpu", meta.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	pod := job.Spec.Template.Spec
	main := pod.Containers[0]
	if *pod.AutomountServiceAccountToken || *main.SecurityContext.Privileged || *main.SecurityContext.AllowPrivilegeEscalation ||
		main.Resources.Requests.Cpu().String() != "2" || main.Resources.Requests.Memory().String() != "4Gi" || len(main.Resources.Requests) != 2 {
		t.Fatalf("unexpected CPU pod: %+v", pod)
	}
	if !main.VolumeMounts[2].ReadOnly || main.VolumeMounts[2].MountPath != "/data/demo-data" {
		t.Fatalf("dataset mount = %+v", main.VolumeMounts)
	}
	for _, mount := range main.VolumeMounts {
		if mount.Name == "git-auth" {
			t.Fatal("main container can mount Git credential")
		}
	}
	if len(pod.InitContainers[0].VolumeMounts) != 3 {
		t.Fatal("missing patch or credential mount")
	}
	cms, _ := client.CoreV1().ConfigMaps("u-alice").List(ctx, meta.ListOptions{})
	secrets, _ := client.CoreV1().Secrets("u-alice").List(ctx, meta.ListOptions{})
	if len(cms.Items) != 1 || len(secrets.Items) != 1 || cms.Items[0].Data["changes.patch"] != "a patch" ||
		cms.Items[0].OwnerReferences[0].UID != "job-uid" || secrets.Items[0].OwnerReferences[0].UID != "job-uid" {
		t.Fatal("Git inputs lack workload ownership or content")
	}
	req.Name, req.Kind, req.Flavor, req.Git.Patch = "distributed", "pytorch", "vgpu", ""
	req.Distributed = &api.DistributedConfig{Workers: 2}
	req.MountWorkspace = ptr.To(false)
	if _, err := m.SubmitJob(ctx, "u-alice", nil, req, ""); err != nil {
		t.Fatal(err)
	}
	pt, err := dyn.Resource(PyTorchJobs).Namespace("u-alice").Get(ctx, "distributed", meta.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	workers, _, _ := unstructured.NestedInt64(pt.Object, "spec", "pytorchReplicaSpecs", "Worker", "replicas")
	masters, _, _ := unstructured.NestedInt64(pt.Object, "spec", "pytorchReplicaSpecs", "Master", "replicas")
	template, _, _ := unstructured.NestedMap(pt.Object, "spec", "pytorchReplicaSpecs", "Worker", "template")
	var worker core.PodTemplateSpec
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(template, &worker); err != nil {
		t.Fatal(err)
	}
	limits := worker.Spec.Containers[0].Resources.Limits
	for name, want := range map[core.ResourceName]string{"nvidia.com/gpu": "1", "nvidia.com/gpumem": "8192", "nvidia.com/gpucores": "25"} {
		q := limits[name]
		if q.String() != want {
			t.Errorf("%s = %v", name, q.String())
		}
	}
	if workers != 2 || masters != 1 || pt.GetLabels()["kueue.x-k8s.io/queue-name"] != "gpu" || len(worker.Spec.InitContainers[0].VolumeMounts) != 1 {
		t.Fatal("unexpected PyTorchJob replicas, queue, or clean clone")
	}
}
