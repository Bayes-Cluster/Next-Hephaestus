package k8s

import (
	"context"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/store"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	batch "k8s.io/api/batch/v1"
	core "k8s.io/api/core/v1"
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

// groupContext records the group that test submissions run under.
func groupContext(ctx context.Context) context.Context {
	return config.WithGroup(ctx, api.Group{ID: "lab"})
}

func TestListJobsFilters(t *testing.T) {
	cfg := &config.Config{}
	cfg.Tenant.KueueAPIVersion = "kueue.x-k8s.io/v1beta1"
	job := func(name string, created int64, queued bool) *batch.Job {
		j := &batch.Job{ObjectMeta: meta.ObjectMeta{
			Name: name, Namespace: "tenant", CreationTimestamp: meta.NewTime(time.Unix(created, 0)),
			Labels: map[string]string{flavorLabel: "cpu-small"},
		}}
		if queued {
			j.Labels[queueLabel] = "default"
		}
		return j
	}
	client := fake.NewSimpleClientset(job("newer", 3, false), job("match", 2, true), job("older", 1, true))
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		JobSets: "JobSetList", {Group: "kueue.x-k8s.io", Version: "v1beta1", Resource: "workloads"}: "WorkloadList",
	})
	jobs := New(client, dyn, cfg).Jobs
	got, err := jobs.ListJobs(t.Context(), "tenant", api.JobListOptions{Limit: 1, Status: "queued", Kind: "job"})
	if err != nil || len(got) != 1 || got[0].Name != "match" || got[0].Status != "Queued" {
		t.Fatalf("matching jobs = %v, err = %v", got, err)
	}
	got, err = jobs.ListJobs(t.Context(), "tenant", api.JobListOptions{Kind: "jobset"})
	if err != nil || len(got) != 0 {
		t.Fatalf("matching jobsets = %v, err = %v", got, err)
	}
}

func TestSubmitCPUAndJobSet(t *testing.T) {
	t.Setenv("HEPH_JOB_LOG_HELPER_IMAGE", "server:log-helper")
	ctx := context.Background()
	cfg, err := config.Load("../../configs/server.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Workload.FinishedTTLSeconds = 3600
	cfg.StoragePool.SharedStorageClass = "shared"
	cfg.Flavors = append(cfg.Flavors, api.FlavorInfo{Name: "vgpu", CPU: "4", Memory: "16Gi", GPU: 1, GPUMemMiB: 8192, GPUCores: 25, SupportedKinds: []string{api.KindJobSet}})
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
	req.ActiveDeadlineSeconds = ptr.To(int64(600))
	req.BackoffLimit = ptr.To(int32(5))
	for _, tc := range []struct {
		kind     string
		deadline int64
		retries  int32
		message  string
	}{
		{"job", 0, 0, "active_deadline_seconds"},
		{"job", -1, 0, "active_deadline_seconds"},
		{"job", 9223372037, 0, "active_deadline_seconds"},
		{"job", 600, -1, "backoff_limit"},
		{"job", 600, 6, "backoff_limit"},
		{"jobset", 600, 0, "JobSet"},
	} {
		bad := req
		bad.Kind, bad.ActiveDeadlineSeconds, bad.BackoffLimit = tc.kind, &tc.deadline, &tc.retries
		if _, err := m.Jobs.SubmitJob(groupContext(ctx), "u-alice", bad, ""); err == nil || !strings.Contains(err.Error(), tc.message) {
			t.Fatalf("expected %q validation error, got %v", tc.message, err)
		}
	}
	if _, err := m.Jobs.SubmitJob(groupContext(ctx), "u-alice", req, "oauth-token"); err != nil {
		t.Fatal(err)
	}
	job, err := client.BatchV1().Jobs("u-alice").Get(ctx, "cpu", meta.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got := ptr.Deref(job.Spec.TTLSecondsAfterFinished, -1); got != 3600 {
		t.Fatalf("batch Job TTL = %d, want 3600", got)
	}
	wantClone := api.WorkloadCloneConfig{Image: req.Image, Command: req.Command, Datasets: req.Datasets}
	if got := job.Annotations[cloneConfigAnnotation]; got != encodeCloneConfig(wantClone) {
		t.Fatal("job clone annotation differs from reusable configuration")
	}
	if !ptr.Deref(job.Spec.Suspend, false) || ptr.Deref(job.Spec.ActiveDeadlineSeconds, 0) != 600 || ptr.Deref(job.Spec.BackoffLimit, -1) != 5 {
		t.Fatalf("unexpected Job execution policy: %+v", job.Spec)
	}
	pod := job.Spec.Template.Spec
	main := pod.Containers[0]
	installer := pod.InitContainers[1]
	if installer.Image != "server:log-helper" || ptr.Deref(installer.SecurityContext.RunAsUser, -1) != 0 ||
		!ptr.Deref(installer.SecurityContext.ReadOnlyRootFilesystem, false) ||
		len(installer.VolumeMounts) != 1 || installer.VolumeMounts[0].Name != "heph-helper" ||
		pod.SecurityContext != nil {
		t.Fatalf("helper installer must have write access only to its emptyDir: %+v", installer)
	}
	if !slices.Equal(main.Command, []string{"/heph-helper/hephaestus-server", "storage-helper", "run-with-log", "/heph-run/logs/$(HEPH_LOG_POD).log", "python", "train.py"}) {
		t.Fatalf("missing log launcher: %v", main.Command)
	}
	source := pod.InitContainers[0].VolumeMounts[0]
	if source.Name != "source" || source.SubPath != "" {
		t.Fatalf("Git init must use a fresh checkout on each Pod attempt: %+v", source)
	}
	if !slices.ContainsFunc(pod.Volumes, func(v core.Volume) bool {
		return v.Name == source.Name && v.EmptyDir != nil
	}) {
		t.Fatal("Git checkout must be backed by Pod-local storage")
	}
	runDir := job.Annotations[runDirectoryAnnotation]
	if !slices.ContainsFunc(pod.Volumes, func(v core.Volume) bool {
		return v.Name == "workspace" && v.PersistentVolumeClaim != nil && v.PersistentVolumeClaim.ClaimName == cfg.Tenant.Workspace.Name
	}) {
		t.Fatal("run logs must use the tenant workspace PVC")
	}
	logPod := core.Pod{ObjectMeta: meta.ObjectMeta{Name: "cpu-attempt", Annotations: job.Spec.Template.Annotations}}
	if got, want := podStatus(logPod).LogPath, "/workspace/"+runDir+"/logs/cpu-attempt.log"; got != want {
		t.Fatalf("workspace log path = %q, want %q", got, want)
	}
	if runDir == "" || !slices.ContainsFunc(main.VolumeMounts, func(m core.VolumeMount) bool {
		return m.Name == "workspace" && m.MountPath == "/heph-run" && m.SubPath == runDir
	}) {
		t.Fatal("retry attempts must share the retained run output directory")
	}
	testGitRetryCheckouts(t, pod.InitContainers[0].Command)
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
	cfg.StoragePool.SharedStorageClass = ""
	req.ActiveDeadlineSeconds, req.BackoffLimit = nil, nil
	req.Replicas = ptr.To(int32(2))
	if _, err := m.Jobs.SubmitJob(groupContext(ctx), "u-alice", req, ""); err == nil || !strings.Contains(err.Error(), "ReadWriteMany") {
		t.Fatalf("expected RWX guard for multiple replicas, got %v", err)
	}
	req.MountWorkspace = ptr.To(false)
	req.Replicas = ptr.To(int32(0))
	if _, err := m.Jobs.SubmitJob(groupContext(ctx), "u-alice", req, ""); err == nil {
		t.Fatal("accepted zero replicas")
	}
	req.Replicas = ptr.To(int32(2))
	if _, err := db.ChangeRuntimeSetting(ctx, cfg, "admin", "workload.finished_ttl_seconds", []byte("7200")); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Jobs.SubmitJob(groupContext(ctx), "u-alice", req, ""); err != nil {
		t.Fatal(err)
	}
	set, err := dyn.Resource(JobSets).Namespace("u-alice").Get(ctx, "distributed", meta.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	replicated, _, _ := unstructured.NestedSlice(set.Object, "spec", "replicatedJobs")
	suspended, _, _ := unstructured.NestedBool(set.Object, "spec", "suspend")
	if len(replicated) != 1 || !suspended || set.GetLabels()[queueLabel] != config.QueueName("lab") || set.GetLabels()[groupLabel] != "lab" {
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

func testGitRetryCheckouts(t *testing.T, command []string) {
	t.Helper()
	repo := t.TempDir()
	runGit := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("git", append([]string{"-C", repo}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	runGit("init")
	runGit("-c", "user.name=Test", "-c", "user.email=test@example.com", "commit", "--allow-empty", "-m", "initial")
	commit := runGit("rev-parse", "HEAD")
	for attempt := 0; attempt < 2; attempt++ {
		source := t.TempDir()
		// Use a local fixture repository and map the init container's mounts to temp paths.
		script := strings.NewReplacer("/source", `"$3"`, "/git-auth", `"$3/../git-auth"`, "/git-patch", `"$3/../git-patch"`,
			"protocol.https.allow=always", "protocol.file.allow=always").Replace(command[2])
		out, err := exec.Command(command[0], command[1], script, command[3], repo, commit, source).CombinedOutput()
		if err != nil {
			t.Fatalf("checkout attempt %d: %v: %s", attempt+1, err, out)
		}
		if err := os.WriteFile(filepath.Join(source, "attempt-output"), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestSubmissionRunsUnderTheRequestGroup(t *testing.T) {
	cfg, err := config.Load("../../configs/server.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Datasets = []config.Dataset{{DatasetInfo: api.DatasetInfo{Name: "demo-data", MountPath: "/data/demo-data"},
		PVCName: "dataset-demo-data", StorageClass: "shared-readonly", AllowedGroups: []string{"research"}}}
	client := fake.NewSimpleClientset()
	m := New(client, dynamicfake.NewSimpleDynamicClient(runtime.NewScheme()), cfg)
	ctx, ns := t.Context(), "u-alice"
	req := api.SubmitJobRequest{Name: "cpu", Flavor: "cpu-small", Image: "pytorch-cpu", Command: []string{"true"},
		Git: api.GitContext{RepoURL: cfg.Auth.IssuerURL + "/alice/demo.git", CommitSHA: strings.Repeat("a", 40)}}
	// Without a group a workload has neither a queue nor a balance to bill.
	if _, err := m.Jobs.SubmitJob(ctx, ns, req, ""); err == nil {
		t.Fatal("accepted a submission without a group")
	}
	req.Datasets = []string{"demo-data"}
	for _, g := range []api.Group{{ID: "lab"}, {ID: "lab", AllowedDatasets: []string{}, DatasetsOverridden: true}} {
		if _, err := m.Jobs.SubmitJob(config.WithGroup(ctx, g), ns, req, ""); err == nil {
			t.Fatalf("group %+v mounted a dataset outside its allowlist", g)
		}
	}
	req.Name = "allowed"
	if _, err := m.Jobs.SubmitJob(config.WithGroup(ctx, api.Group{ID: "research"}), ns, req, ""); err != nil {
		t.Fatalf("configured dataset under an allowed group: %v", err)
	}
	req.Name, req.Datasets = "cpu", nil
	under := config.WithGroup(ctx, api.Group{ID: "lab"})
	if _, err := m.Jobs.SubmitJob(under, ns, req, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := m.DevPods.CreateDevPod(under, ns, api.CreateDevPodRequest{Name: "studio", Flavor: "cpu-small", Image: "pytorch-cpu"}); err != nil {
		t.Fatal(err)
	}
	job, err := client.BatchV1().Jobs(ns).Get(ctx, "cpu", meta.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	d, err := client.AppsV1().Deployments(ns).Get(ctx, "studio", meta.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	// Every flavor of the group is queued through the group's LocalQueue.
	queue := config.QueueName("lab")
	if job.Labels[queueLabel] != queue || job.Labels[groupLabel] != "lab" || job.Spec.Template.Labels[groupLabel] != "lab" ||
		d.Labels[queueLabel] != queue || d.Labels[groupLabel] != "lab" || d.Spec.Template.Labels[groupLabel] != "lab" {
		t.Fatalf("job labels = %v / %v, DevPod labels = %v / %v", job.Labels, job.Spec.Template.Labels, d.Labels, d.Spec.Template.Labels)
	}
	pod := func(name string, labels map[string]string) {
		t.Helper()
		p := &core.Pod{ObjectMeta: meta.ObjectMeta{Name: name, Namespace: ns, UID: types.UID(name), Labels: labels},
			Spec: job.Spec.Template.Spec, Status: core.PodStatus{Phase: core.PodRunning}}
		if _, err := client.CoreV1().Pods(ns).Create(ctx, p, meta.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	pod("billed", job.Spec.Template.Labels)
	legacy := maps.Clone(job.Spec.Template.Labels)
	delete(legacy, groupLabel)
	pod("legacy", legacy)
	samples, err := m.Observer.BillingSamples(ctx)
	if err != nil || len(samples) != 1 || samples[0].Namespace != ns || samples[0].GroupID != "lab" || samples[0].Bucket.WorkloadUID != "billed" {
		t.Fatalf("samples = %+v, %v", samples, err)
	}
}
