package k8s

import (
	"context"
	"strings"
	"testing"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/store"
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

func TestSubmitCPUAndJobSet(t *testing.T) {
	ctx := context.Background()
	cfg, err := config.Load("../../configs/server.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Workload.FinishedTTLSeconds = 3600
	cfg.Flavors = append(cfg.Flavors, api.FlavorInfo{Name: "vgpu", LocalQueue: "gpu", CPU: "4", Memory: "16Gi", GPU: 1, GPUMemMiB: 8192, GPUCores: 25, SupportedKinds: []string{api.KindJobSet}})
	client := fake.NewSimpleClientset(&core.PersistentVolumeClaim{
		ObjectMeta: meta.ObjectMeta{Name: cfg.Tenant.Workspace.Name, Namespace: "u-alice"},
		Spec:       core.PersistentVolumeClaimSpec{AccessModes: []core.PersistentVolumeAccessMode{core.ReadWriteOnce}},
	})
	client.PrependReactor("create", "jobs", func(action ktesting.Action) (bool, runtime.Object, error) {
		action.(ktesting.CreateAction).GetObject().(*batch.Job).UID = "job-uid"
		return false, nil, nil
	})
	dyn := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme())
	m := New(client, dyn, cfg)
	db, err := store.Open(ctx, "sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.SeedCatalog(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	if err := m.Transfers.ConfigureData(db); err != nil {
		t.Fatal(err)
	}
	req := api.SubmitJobRequest{Name: "cpu", Kind: "job", Flavor: "cpu-small", Image: "pytorch-cpu", Command: []string{"python", "train.py"}, Datasets: []string{"demo-data"},
		Git: api.GitContext{RepoURL: cfg.Auth.IssuerURL + "/alice/demo.git", CommitSHA: strings.Repeat("a", 40), Patch: "a patch"}}
	if _, err := m.Jobs.SubmitJob(ctx, "u-alice", nil, req, "oauth-token"); err != nil {
		t.Fatal(err)
	}
	job, err := client.BatchV1().Jobs("u-alice").Get(ctx, "cpu", meta.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got := ptr.Deref(job.Spec.TTLSecondsAfterFinished, -1); got != 3600 {
		t.Fatalf("batch Job TTL = %d, want 3600", got)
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
	req.Name, req.Kind, req.Flavor, req.Git.Patch = "distributed", "jobset", "vgpu", ""
	req.Replicas = ptr.To(int32(2))
	if _, err := m.Jobs.SubmitJob(ctx, "u-alice", nil, req, ""); err == nil || !strings.Contains(err.Error(), "ReadWriteMany") {
		t.Fatalf("expected RWX guard for multiple replicas, got %v", err)
	}
	req.MountWorkspace = ptr.To(false)
	req.Replicas = ptr.To(int32(0))
	if _, err := m.Jobs.SubmitJob(ctx, "u-alice", nil, req, ""); err == nil {
		t.Fatal("accepted zero replicas")
	}
	req.Replicas = ptr.To(int32(2))
	if _, err := db.ChangeRuntimeSetting(ctx, cfg, "admin", "workload.finished_ttl_seconds", []byte("7200")); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Jobs.SubmitJob(ctx, "u-alice", nil, req, ""); err != nil {
		t.Fatal(err)
	}
	set, err := dyn.Resource(JobSets).Namespace("u-alice").Get(ctx, "distributed", meta.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	replicated, _, _ := unstructured.NestedSlice(set.Object, "spec", "replicatedJobs")
	suspended, _, _ := unstructured.NestedBool(set.Object, "spec", "suspend")
	if len(replicated) != 1 || !suspended || set.GetLabels()["kueue.x-k8s.io/queue-name"] != "gpu" {
		t.Fatalf("unexpected JobSet spec: %+v", set.Object)
	}
	entry := replicated[0].(map[string]any)
	if entry["name"] != "worker" || entry["replicas"] != int64(1) {
		t.Fatalf("unexpected replicated job: %+v", entry)
	}
	template, _, _ := unstructured.NestedMap(entry, "template")
	var jobTemplate batch.JobTemplateSpec
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(template, &jobTemplate); err != nil {
		t.Fatal(err)
	}
	spec := jobTemplate.Spec
	if got := ptr.Deref(spec.TTLSecondsAfterFinished, -1); got != 7200 {
		t.Fatalf("JobSet member Job TTL = %d, want 7200", got)
	}
	if ptr.Deref(spec.Parallelism, 0) != 2 || ptr.Deref(spec.Completions, 0) != 2 ||
		ptr.Deref(spec.CompletionMode, "") != batch.IndexedCompletion || ptr.Deref(spec.BackoffLimit, -1) != 0 {
		t.Fatalf("unexpected indexed Job template: %+v", spec)
	}
	worker := spec.Template
	limits := worker.Spec.Containers[0].Resources.Limits
	for name, want := range map[core.ResourceName]string{"nvidia.com/gpu": "1", "nvidia.com/gpumem": "8192", "nvidia.com/gpucores": "25"} {
		q := limits[name]
		if q.String() != want {
			t.Errorf("%s = %v", name, q.String())
		}
	}
	container := worker.Spec.Containers[0]
	if container.Name != "workload" || len(worker.Spec.InitContainers[0].VolumeMounts) != 1 {
		t.Fatal("unexpected workload container or clean clone")
	}
	env := map[string]core.EnvVar{}
	for _, value := range container.Env {
		env[value.Name] = value
	}
	for name, want := range map[string]string{
		"WORLD_SIZE": "2", "NNODES": "2", "MASTER_PORT": "29500", "COORDINATOR_PORT": "29500",
		"MASTER_ADDR":      "distributed-worker-0-0.distributed.u-alice.svc.cluster.local",
		"COORDINATOR_ADDR": "distributed-worker-0-0.distributed.u-alice.svc.cluster.local",
	} {
		if env[name].Value != want {
			t.Errorf("%s = %q, want %q", name, env[name].Value, want)
		}
	}
	for _, name := range []string{"RANK", "NODE_RANK"} {
		if source := env[name].ValueFrom; source == nil || source.FieldRef == nil ||
			source.FieldRef.FieldPath != "metadata.annotations['batch.kubernetes.io/job-completion-index']" {
			t.Errorf("%s must use the Job completion index", name)
		}
	}
}
