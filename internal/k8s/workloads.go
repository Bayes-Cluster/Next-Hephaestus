package k8s

import (
	"context"
	"crypto/rand"
	"fmt"
	"math"
	"os"
	"path"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/store"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	batch "k8s.io/api/batch/v1"
	core "k8s.io/api/core/v1"
	apie "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/utils/ptr"
)

const (
	queueLabel    = "kueue.x-k8s.io/queue-name"
	groupLabel    = "next-hephaestus.io/group"
	flavorLabel   = "next-hephaestus.io/flavor"
	containerName = "workload"
	jobSetKind    = "JobSet"
	jobSetVersion = "jobset.x-k8s.io/v1alpha2"
	jobSetLabel   = "jobset.sigs.k8s.io/jobset-name"
	jobIndexField = "metadata.annotations['batch.kubernetes.io/job-completion-index']"
)

var (
	JobSets   = schema.GroupVersionResource{Group: "jobset.x-k8s.io", Version: "v1alpha2", Resource: "jobsets"}
	commitSHA = regexp.MustCompile(`^(?:[[:xdigit:]]{40}|[[:xdigit:]]{64})$`)
)

func invalid(format string, args ...any) error {
	return api.Error{Code: "INVALID_ARGUMENT", Message: fmt.Sprintf(format, args...)}
}

// requestGroup returns the group a submission runs and is billed under. Workloads without one
// have neither a queue nor a balance.
func requestGroup(ctx context.Context) (api.Group, error) {
	g := config.Group(ctx)
	if g.ID == "" {
		return g, api.Error{Code: "FORBIDDEN", Message: "no group selected"}
	}
	return g, nil
}

func randomName(prefix string) (string, error) {
	var b [10]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return fmt.Sprintf("%s%x", prefix, b), nil
}

func (m *Jobs) SubmitJob(ctx context.Context, namespace string, req api.SubmitJobRequest, token string, username ...string) (api.JobInfo, error) {
	var prefetch []core.Secret
	defer m.lockTenantStorage(namespace, false)()
	group, err := requestGroup(ctx)
	if err != nil {
		return api.JobInfo{}, err
	}
	if req.Kind == "" {
		req.Kind = api.KindJob
	}
	if req.Kind != api.KindJob && req.Kind != api.KindJobSet {
		return api.JobInfo{}, invalid("kind must be job or jobset")
	}
	if req.Kind == api.KindJobSet && (req.ActiveDeadlineSeconds != nil || req.BackoffLimit != nil) {
		return api.JobInfo{}, invalid("active_deadline_seconds and backoff_limit are unsupported for JobSets")
	}
	const maxDeadlineSeconds = math.MaxInt64 / int64(time.Second)
	if req.ActiveDeadlineSeconds != nil && (*req.ActiveDeadlineSeconds <= 0 || *req.ActiveDeadlineSeconds > maxDeadlineSeconds) {
		return api.JobInfo{}, invalid("active_deadline_seconds must be between 1 and %d", maxDeadlineSeconds)
	}
	const maxJobRetries = 5
	retries := ptr.Deref(req.BackoffLimit, 0)
	if retries < 0 || retries > maxJobRetries {
		return api.JobInfo{}, invalid("backoff_limit must be between 0 and %d", maxJobRetries)
	}
	if req.Name == "" {
		name, err := randomName("job-")
		if err != nil {
			return api.JobInfo{}, err
		}
		req.Name = name
	}
	// Leave room for the replicated Job and indexed pod hostname suffixes.
	maxName := 63
	if req.Kind == api.KindJobSet {
		maxName = 45
	}
	if !config.IsLabel(req.Name) || len(req.Name) > maxName {
		return api.JobInfo{}, invalid("name must be an RFC 1123 label of at most %d characters", maxName)
	}
	replicas := ptr.Deref(req.Replicas, 1)
	if replicas < 1 || (req.Kind == api.KindJob && replicas > 1) {
		return api.JobInfo{}, invalid("invalid replica count for %s", req.Kind)
	}
	catalog, err := store.ResolveCatalog(ctx, m.dataStore, m.cfg)
	if err != nil {
		return api.JobInfo{}, err
	}
	flavor, err := resolveFlavor(ctx, catalog.Flavors, req.Flavor, req.Kind)
	if err != nil {
		return api.JobInfo{}, err
	}
	image, err := resolveImage(catalog.Images, launchImage(catalog.Images, req.Image), false)
	if err != nil {
		return api.JobInfo{}, err
	}
	if len(req.Command) == 0 || strings.TrimSpace(req.Command[0]) == "" {
		return api.JobInfo{}, invalid("command is required")
	}
	settings := m.dataStore.EffectiveSettings(ctx, m.cfg)
	req.Git, token, err = m.gitCloneInput(&settings, req.Git, token)
	if err != nil {
		return api.JobInfo{}, err
	}
	selected, err := m.datasets(ctx, req.Datasets, req.Env)
	if err != nil {
		return api.JobInfo{}, err
	}
	inputName, err := randomName("heph-git-")
	if err != nil {
		return api.JobInfo{}, err
	}
	template := m.podTemplate(req, flavor, image.Image, inputName, token != "", selected)
	template.Annotations = rateAnnotations(catalog.Version, flavor, m.cfg.Billing.CardMemoryMiB)
	logImage := os.Getenv("HEPH_JOB_LOG_HELPER_IMAGE")
	shared := m.cfg.StoragePool.SharedStorageClass != ""
	if (shared || logImage != "") && ptr.Deref(req.MountWorkspace, true) {
		dir := path.Join("runs", req.Name, strings.TrimPrefix(inputName, "heph-git-"))
		if template.Annotations == nil {
			template.Annotations = map[string]string{}
		}
		template.Annotations[runDirectoryAnnotation] = dir
		// Retry Pods need a fresh checkout, while their run outputs share the PVC.
		m.storage.retainRunDirectory(&template.Spec, dir, shared && req.Git.RepoURL != "" && retries == 0, replicas > 1)
		if logImage != "" {
			template.Annotations[workspaceLogAnnotation] = path.Join("/workspace", dir, "logs")
			addJobLogLauncher(&template.Spec, logImage)
		}
	}
	if err := m.storage.applyStorage(ctx, settings.Server, namespace, req.WorkloadStorage, flavor, req.Kind == api.KindJobSet && replicas > 1, &template.Spec, &prefetch); err != nil {
		return api.JobInfo{}, err
	}

	// Both workload kinds share one API name in the tenant.
	if _, err := m.getObject(ctx, namespace, req.Name); err == nil {
		return api.JobInfo{}, api.Error{Code: "ALREADY_EXISTS", Message: "job already exists"}
	} else if !apie.IsNotFound(err) {
		return api.JobInfo{}, err
	}

	kind := "Job"
	version := "batch/v1"
	// The queue label sends every flavor of the group to its ClusterQueue.
	labels := map[string]string{queueLabel: config.QueueName(group.ID), groupLabel: group.ID, flavorLabel: flavor.Name}
	template.Labels = map[string]string{managedLabel: managedValue, kindLabel: req.Kind, flavorLabel: flavor.Name, meterNameLabel: req.Name, groupLabel: group.ID}
	metadata := meta.ObjectMeta{Name: req.Name, Namespace: namespace, Labels: labels, Annotations: template.Annotations}
	if metadata.Annotations == nil {
		metadata.Annotations = map[string]string{}
	}
	metadata.Annotations[cloneConfigAnnotation] = encodeCloneConfig(api.WorkloadCloneConfig{
		Image: req.Image, Command: req.Command, Bindings: req.Bindings, Datasets: req.Datasets, Replicas: req.Replicas,
	})
	if m.historyStore != nil {
		metadata.Finalizers = []string{historyFinalizer}
		template.Finalizers = metadata.Finalizers
	}
	var object meta.Object
	if req.Kind == api.KindJob {
		job := &batch.Job{ObjectMeta: metadata, Spec: batch.JobSpec{
			Suspend: ptr.To(true), Template: template, BackoffLimit: ptr.To(retries),
			ActiveDeadlineSeconds:   req.ActiveDeadlineSeconds,
			TTLSecondsAfterFinished: ptr.To(settings.Workload.FinishedTTLSeconds),
		}}
		object, err = m.client.BatchV1().Jobs(namespace).Create(ctx, job, meta.CreateOptions{})
	} else {
		kind, version = jobSetKind, jobSetVersion
		labels[managedLabel], labels[kindLabel] = managedValue, api.KindJobSet
		set, convErr := buildJobSet(metadata, template, replicas, settings.Workload.FinishedTTLSeconds)
		if convErr != nil {
			return api.JobInfo{}, convErr
		}
		object, err = m.dynamic.Resource(JobSets).Namespace(namespace).Create(ctx, set, meta.CreateOptions{})
	}
	if err != nil {
		return api.JobInfo{}, err
	}

	err = m.transfers.createPrefetch(ctx, namespace, prefetch, version, kind, object)
	if err == nil {
		err = m.createGitInputs(ctx, namespace, inputName, req.Git.Patch, token, version, kind, object, username...)
	}
	if err != nil {
		return api.JobInfo{}, rollbackSubmission(ctx, err, func(cleanup context.Context) error {
			return m.deleteObject(cleanup, namespace, req.Name, req.Kind, object.GetUID())
		})
	}
	m.recordJob(ctx, object, false)
	return jobInfo(object, req.Kind, "Queued"), nil
}

func buildJobSet(metadata meta.ObjectMeta, template core.PodTemplateSpec, replicas, finishedTTLSeconds int32) (*unstructured.Unstructured, error) {
	size := strconv.Itoa(int(replicas))
	addr := fmt.Sprintf("%s-worker-0-0.%s.%s.svc.cluster.local", metadata.Name, metadata.Name, metadata.Namespace)
	index := &core.EnvVarSource{FieldRef: &core.ObjectFieldSelector{FieldPath: jobIndexField}}
	env := []core.EnvVar{
		{Name: "WORLD_SIZE", Value: size}, {Name: "NNODES", Value: size},
		{Name: "RANK", ValueFrom: index}, {Name: "NODE_RANK", ValueFrom: index},
		{Name: "MASTER_ADDR", Value: addr}, {Name: "COORDINATOR_ADDR", Value: addr},
		{Name: "MASTER_PORT", Value: "29500"}, {Name: "COORDINATOR_PORT", Value: "29500"},
	}
	container := &template.Spec.Containers[0]
	container.Env = slices.DeleteFunc(container.Env, func(v core.EnvVar) bool {
		return slices.ContainsFunc(env, func(required core.EnvVar) bool { return v.Name == required.Name })
	})
	container.Env = append(container.Env, env...)
	raw, err := runtime.DefaultUnstructuredConverter.ToUnstructured(&batch.JobTemplateSpec{
		ObjectMeta: meta.ObjectMeta{Finalizers: metadata.Finalizers},
		Spec: batch.JobSpec{
			Template: template, Parallelism: &replicas, Completions: &replicas,
			CompletionMode: ptr.To(batch.IndexedCompletion), BackoffLimit: ptr.To(int32(0)),
			TTLSecondsAfterFinished: &finishedTTLSeconds,
		},
	})
	if err != nil {
		return nil, err
	}
	set := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": jobSetVersion, "kind": jobSetKind,
		"spec": map[string]any{
			"suspend":        true,
			"network":        map[string]any{"enableDNSHostnames": true, "publishNotReadyAddresses": true},
			"coordinator":    map[string]any{"replicatedJob": "worker", "jobIndex": int64(0), "podIndex": int64(0)},
			"failurePolicy":  map[string]any{"maxRestarts": int64(0)},
			"successPolicy":  map[string]any{"operator": "All", "targetReplicatedJobs": []any{"worker"}},
			"replicatedJobs": []any{map[string]any{"name": "worker", "replicas": int64(1), "template": raw}},
		},
	}}
	set.SetName(metadata.Name)
	set.SetNamespace(metadata.Namespace)
	set.SetLabels(metadata.Labels)
	set.SetAnnotations(metadata.Annotations)
	set.SetFinalizers(metadata.Finalizers)
	return set, nil
}

func (m *Jobs) createGitInputs(ctx context.Context, namespace, inputName, patch, token, version, kind string, object meta.Object, username ...string) error {
	owner := meta.OwnerReference{APIVersion: version, Kind: kind, Name: object.GetName(), UID: object.GetUID(), Controller: ptr.To(true)}
	inputMeta := meta.ObjectMeta{Name: inputName, Namespace: namespace, OwnerReferences: []meta.OwnerReference{owner}}
	if patch != "" {
		_, err := m.client.CoreV1().ConfigMaps(namespace).Create(ctx, &core.ConfigMap{
			ObjectMeta: inputMeta, Immutable: ptr.To(true), Data: map[string]string{"changes.patch": patch},
		}, meta.CreateOptions{})
		if err != nil {
			return err
		}
	}
	if token != "" {
		login := "oauth2"
		if len(username) > 0 && username[0] != "" {
			login = username[0]
		}
		inputMeta.Labels = map[string]string{gitCredentialLabel: "true"}
		inputMeta.Annotations = map[string]string{gitCredentialExpiry: time.Now().UTC().Add(gitCredentialLifetime).Format(time.RFC3339)}
		_, err := m.client.CoreV1().Secrets(namespace).Create(ctx, &core.Secret{
			ObjectMeta: inputMeta, Immutable: ptr.To(true), Type: core.SecretTypeOpaque,
			Data: map[string][]byte{"token": []byte(token), "username": []byte(login)},
		}, meta.CreateOptions{})
		return err
	}
	return nil
}

func resolveFlavor(ctx context.Context, flavors []api.FlavorInfo, name, kind string) (api.FlavorInfo, error) {
	for _, f := range flavors {
		if profile := config.Governance(ctx).IsolationProfile; profile != "" && f.IsolationProfile != profile {
			continue
		}
		if name == "" && kind != api.KindWorkflow && slices.Contains(f.SupportedKinds, kind) {
			return f, nil
		}
		if f.Name == name {
			if !slices.Contains(f.SupportedKinds, kind) {
				return api.FlavorInfo{}, invalid("flavor %q does not support %q", name, kind)
			}
			return f, nil
		}
	}
	return api.FlavorInfo{}, invalid("flavor %q not found", name)
}

func launchImage(images []config.Image, name string) string {
	if name == "" && len(images) > 0 {
		return images[0].Name
	}
	return name
}

func resolveImage(images []config.Image, name string, allowReference bool) (config.Image, error) {
	for _, i := range images {
		if i.Name == name || (allowReference && i.Image == name) {
			return i, nil
		}
	}
	if !allowReference && len(images) == 0 && name != "" && !strings.ContainsAny(name, " \t\n\r") {
		return config.Image{Image: name}, nil
	}
	return config.Image{}, invalid("invalid or unavailable image %q", name)
}

func (m *Jobs) datasets(ctx context.Context, names []string, env map[string]string) ([]config.Dataset, error) {
	allowed := map[string]config.Dataset{}
	for _, d := range m.cfg.GroupDatasets(config.Group(ctx)) {
		allowed[d.Name] = d
	}
	selected := make([]config.Dataset, 0, len(names))
	for _, name := range names {
		d, ok := allowed[name]
		if !ok {
			return nil, api.Error{Code: "FORBIDDEN", Message: fmt.Sprintf("dataset %q is unavailable", name)}
		}
		selected = append(selected, d)
		delete(allowed, name)
	}
	for name := range env {
		if len(validation.IsEnvVarName(name)) != 0 {
			return nil, invalid("invalid environment variable name %q", name)
		}
	}
	return selected, nil
}

const cloneScript = `set -eu
export GIT_TERMINAL_PROMPT=0
export GIT_CONFIG_NOSYSTEM=1
export HOME=/tmp
if [ -f /git-auth/token ]; then
  cat > /tmp/heph-askpass <<'EOF'
#!/bin/sh
case "$1" in
  Username*)
    if [ -f /git-auth/username ]; then cat /git-auth/username; else printf '%s\n' oauth2; fi ;;
  Password*) cat /git-auth/token ;;
  *) exit 1 ;;
esac
EOF
  chmod 700 /tmp/heph-askpass
  export GIT_ASKPASS=/tmp/heph-askpass
fi
git -c http.followRedirects=false -c protocol.allow=never -c protocol.http.allow=always -c protocol.https.allow=always clone --no-checkout -- "$1" /source
git -C /source checkout --detach "$2"
if [ -f /git-patch/changes.patch ]; then
  git -C /source apply /git-patch/changes.patch
fi
`

func (m *Jobs) podTemplate(req api.SubmitJobRequest, f api.FlavorInfo, image, inputName string, withToken bool, datasets []config.Dataset) core.PodTemplateSpec {
	security := &core.SecurityContext{AllowPrivilegeEscalation: ptr.To(false), Privileged: ptr.To(false),
		Capabilities: &core.Capabilities{Drop: []core.Capability{"ALL"}}}
	var volumes []core.Volume
	init := core.Container{Name: "git-clone", Image: m.cfg.Git.InitImage, SecurityContext: security,
		Command:      []string{"/bin/sh", "-c", cloneScript, "git-clone", req.Git.RepoURL, req.Git.CommitSHA},
		VolumeMounts: []core.VolumeMount{{Name: "source", MountPath: "/source"}},
	}
	if req.Git.Patch != "" {
		volumes = append(volumes, core.Volume{Name: "git-patch", VolumeSource: core.VolumeSource{ConfigMap: &core.ConfigMapVolumeSource{LocalObjectReference: core.LocalObjectReference{Name: inputName}}}})
		init.VolumeMounts = append(init.VolumeMounts, core.VolumeMount{Name: "git-patch", MountPath: "/git-patch", ReadOnly: true})
	}
	if withToken {
		volumes = append(volumes, core.Volume{Name: "git-auth", VolumeSource: core.VolumeSource{Secret: &core.SecretVolumeSource{SecretName: inputName, DefaultMode: ptr.To(int32(0400))}}})
		init.VolumeMounts = append(init.VolumeMounts, core.VolumeMount{Name: "git-auth", MountPath: "/git-auth", ReadOnly: true})
	}
	gpuResource := core.ResourceName("nvidia.com/gpu")
	if f.MIGResource != "" {
		gpuResource = core.ResourceName(f.MIGResource)
	}
	resources := core.ResourceList{core.ResourceCPU: resource.MustParse(f.CPU), core.ResourceMemory: resource.MustParse(f.Memory)}
	for name, value := range map[core.ResourceName]int{gpuResource: f.GPU, "nvidia.com/gpumem": f.GPUMemMiB, "nvidia.com/gpucores": f.GPUCores} {
		if value > 0 {
			resources[name] = *resource.NewQuantity(int64(value), resource.DecimalSI)
		}
	}
	env := map[string]string{}
	for name, value := range req.Env {
		env[name] = value
	}
	main := core.Container{Name: containerName, Image: image, Command: req.Command, SecurityContext: security,
		Resources: core.ResourceRequirements{Requests: resources, Limits: resources.DeepCopy()},
	}
	if ptr.Deref(req.MountWorkspace, true) {
		env["UV_CACHE_DIR"] = "/workspace/.cache/uv"
		env["PIP_CACHE_DIR"] = "/workspace/.cache/pip"
		env["HF_HOME"] = "/workspace/.cache/huggingface"
		volumes = append(volumes, core.Volume{Name: "workspace", VolumeSource: core.VolumeSource{PersistentVolumeClaim: &core.PersistentVolumeClaimVolumeSource{ClaimName: m.cfg.Tenant.Workspace.Name}}})
		main.WorkingDir = "/workspace"
		main.VolumeMounts = append(main.VolumeMounts, core.VolumeMount{Name: "workspace", MountPath: "/workspace"})
	}
	for name, value := range env {
		main.Env = append(main.Env, core.EnvVar{Name: name, Value: value})
	}
	sort.Slice(main.Env, func(i, j int) bool { return main.Env[i].Name < main.Env[j].Name })
	if req.Git.RepoURL != "" {
		volumes = append(volumes, core.Volume{Name: "source", VolumeSource: core.VolumeSource{EmptyDir: &core.EmptyDirVolumeSource{}}})
		main.WorkingDir = "/workspace/src"
		main.VolumeMounts = append(main.VolumeMounts, core.VolumeMount{Name: "source", MountPath: main.WorkingDir})
	}
	for i, d := range datasets {
		name := fmt.Sprintf("dataset-%d", i)
		volumes = append(volumes, core.Volume{Name: name, VolumeSource: core.VolumeSource{PersistentVolumeClaim: &core.PersistentVolumeClaimVolumeSource{ClaimName: d.PVCName, ReadOnly: true}}})
		main.VolumeMounts = append(main.VolumeMounts, core.VolumeMount{Name: name, MountPath: d.MountPath, ReadOnly: true})
	}
	spec := core.PodSpec{AutomountServiceAccountToken: ptr.To(false), RestartPolicy: core.RestartPolicyNever,
		NodeSelector: f.NodeSelector}
	if f.RuntimeClass != "" {
		spec.RuntimeClassName = ptr.To(f.RuntimeClass)
	}
	for _, t := range f.Tolerations {
		spec.Tolerations = append(spec.Tolerations, core.Toleration{Key: t.Key, Operator: core.TolerationOperator(t.Operator),
			Value: t.Value, Effect: core.TaintEffect(t.Effect), TolerationSeconds: t.TolerationSeconds})
	}
	if req.Git.RepoURL != "" {
		spec.InitContainers = []core.Container{init}
	}
	spec.Volumes = volumes
	spec.Containers = []core.Container{main}
	return core.PodTemplateSpec{Spec: spec}
}

func (m *Jobs) deleteObject(ctx context.Context, ns, name, kind string, uid types.UID) error {
	opts := meta.DeleteOptions{Preconditions: &meta.Preconditions{UID: &uid}, PropagationPolicy: ptr.To(meta.DeletePropagationBackground)}
	if kind == api.KindJob {
		return m.client.BatchV1().Jobs(ns).Delete(ctx, name, opts)
	}
	return m.dynamic.Resource(JobSets).Namespace(ns).Delete(ctx, name, opts)
}
