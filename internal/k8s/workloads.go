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
	queueLabel     = "kueue.x-k8s.io/queue-name"
	groupLabel     = "next-hephaestus.io/group"
	flavorLabel    = "next-hephaestus.io/flavor"
	containerName  = "workload"
	jobSetKind     = "JobSet"
	jobSetVersion  = "jobset.x-k8s.io/v1alpha2"
	jobSetLabel    = "jobset.sigs.k8s.io/jobset-name"
	jobSetUIDLabel = "jobset.sigs.k8s.io/jobset-uid"
	jobIndexField  = "metadata.annotations['batch.kubernetes.io/job-completion-index']"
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
	const maxDeadlineSeconds = math.MaxInt64 / int64(time.Second)
	if req.ActiveDeadlineSeconds != nil && (*req.ActiveDeadlineSeconds <= 0 || *req.ActiveDeadlineSeconds > maxDeadlineSeconds) {
		return api.JobInfo{}, invalid("active_deadline_seconds must be between 1 and %d", maxDeadlineSeconds)
	}
	const maxJobRetries = 5
	retries := ptr.Deref(req.BackoffLimit, 0)
	if retries < 0 || retries > maxJobRetries {
		return api.JobInfo{}, invalid("backoff_limit must be between 0 and %d", maxJobRetries)
	}
	replicas := ptr.Deref(req.Replicas, 1)
	if replicas < 1 {
		return api.JobInfo{}, invalid("replicas must be at least 1")
	}
	if req.Name == "" {
		name, err := randomName("job-")
		if err != nil {
			return api.JobInfo{}, err
		}
		req.Name = name
	}
	// Child Jobs and indexed pods embed the name; the JobSet webhook admits only
	// names whose longest generated pod name stays a DNS-1035 label.
	maxName := 47 - len(strconv.Itoa(int(replicas-1)))
	if len(validation.IsDNS1035Label(req.Name)) != 0 || len(req.Name) > maxName {
		return api.JobInfo{}, invalid("name must be a DNS-1035 label starting with a lowercase letter, of at most %d characters for %d replicas",
			maxName, replicas)
	}
	catalog, err := store.ResolveCatalog(ctx, m.dataStore, m.cfg)
	if err != nil {
		return api.JobInfo{}, err
	}
	flavor, err := resolveFlavor(ctx, catalog.Flavors, req.Flavor, api.KindJob)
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
	var auth gitAuth
	req.Git, auth, err = m.gitCloneInput(ctx, &settings, req.Git, token, namespace)
	if err != nil {
		return api.JobInfo{}, err
	}
	token = auth.token
	selected, err := m.datasets(ctx, req.Datasets, req.Env)
	if err != nil {
		return api.JobInfo{}, err
	}
	inputName, err := randomName("heph-git-")
	if err != nil {
		return api.JobInfo{}, err
	}
	inputs := gitInputs{auth: auth, clone: jobCloneSpec()}
	if req.Git.RepoURL != "" {
		inputs.name = inputName
	}
	template := m.podTemplate(req, flavor, image.Image, inputs, selected)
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
	if err := m.storage.applyStorage(ctx, settings.Server, namespace, req.WorkloadStorage, flavor, replicas > 1, &template.Spec, &prefetch); err != nil {
		return api.JobInfo{}, err
	}

	// The name is unique per tenant across the single JobSet-backed kind.
	if _, err := m.getObject(ctx, namespace, req.Name); err == nil {
		return api.JobInfo{}, api.Error{Code: "ALREADY_EXISTS", Message: "job already exists"}
	} else if !apie.IsNotFound(err) {
		return api.JobInfo{}, err
	}

	kind, version := jobSetKind, jobSetVersion
	// The queue label sends every flavor of the group to its ClusterQueue.
	labels := map[string]string{queueLabel: config.QueueName(group.ID), groupLabel: group.ID, flavorLabel: flavor.Name, managedLabel: managedValue, kindLabel: api.KindJob}
	template.Labels = map[string]string{managedLabel: managedValue, kindLabel: api.KindJob, flavorLabel: flavor.Name, meterNameLabel: req.Name, groupLabel: group.ID}
	metadata := meta.ObjectMeta{Name: req.Name, Namespace: namespace, Labels: labels, Annotations: template.Annotations}
	if metadata.Annotations == nil {
		metadata.Annotations = map[string]string{}
	}
	metadata.Annotations[cloneConfigAnnotation] = encodeCloneConfig(api.WorkloadCloneConfig{
		Image: req.Image, Command: req.Command, Bindings: req.Bindings, Datasets: req.Datasets, Replicas: req.Replicas,
		ActiveDeadlineSeconds: req.ActiveDeadlineSeconds, BackoffLimit: req.BackoffLimit, Mounts: req.Mounts,
	})
	if m.historyStore != nil {
		metadata.Finalizers = []string{historyFinalizer}
		template.Finalizers = metadata.Finalizers
	}
	set, convErr := buildJobSet(metadata, template, replicas, retries, req.ActiveDeadlineSeconds, settings.Workload.FinishedTTLSeconds)
	if convErr != nil {
		return api.JobInfo{}, convErr
	}
	object, err := m.dynamic.Resource(JobSets).Namespace(namespace).Create(ctx, set, meta.CreateOptions{})
	if err != nil {
		return api.JobInfo{}, err
	}

	err = m.transfers.createPrefetch(ctx, namespace, prefetch, version, kind, object)
	if err == nil {
		err = m.createGitInputs(ctx, namespace, inputName, req.Git.Patch, token, version, kind, object, username...)
	}
	if err != nil {
		return api.JobInfo{}, rollbackSubmission(ctx, err, func(cleanup context.Context) error {
			return m.deleteObject(cleanup, namespace, req.Name, object.GetUID())
		})
	}
	m.recordJob(ctx, object, false)
	return jobInfo(object, api.KindJob, "Queued"), nil
}

func buildJobSet(metadata meta.ObjectMeta, template core.PodTemplateSpec, replicas, retries int32, deadline *int64, finishedTTLSeconds int32) (*unstructured.Unstructured, error) {
	size := strconv.Itoa(int(replicas))
	addr, network := "127.0.0.1", map[string]any{"enableDNSHostnames": false, "publishNotReadyAddresses": false}
	if replicas > 1 {
		addr = fmt.Sprintf("%s-worker-0-0.%s.%s.svc.cluster.local", metadata.Name, metadata.Name, metadata.Namespace)
		network = map[string]any{"enableDNSHostnames": true, "publishNotReadyAddresses": true}
	}
	index := &core.EnvVarSource{FieldRef: &core.ObjectFieldSelector{FieldPath: jobIndexField}}
	env := []core.EnvVar{
		{Name: "WORLD_SIZE", Value: size}, {Name: "NNODES", Value: size},
		{Name: "RANK", ValueFrom: index}, {Name: "NODE_RANK", ValueFrom: index},
		{Name: "MASTER_ADDR", Value: addr}, {Name: "MASTER_PORT", Value: "29500"},
	}
	container := &template.Spec.Containers[0]
	container.Env = slices.DeleteFunc(container.Env, func(v core.EnvVar) bool {
		return slices.ContainsFunc(env, func(required core.EnvVar) bool { return v.Name == required.Name })
	})
	container.Env = append(container.Env, env...)
	// A single replica retries on its own; a group fails fast and the JobSet
	// recreates every child Job while Kueue keeps the admission.
	backoff, restarts := retries, int64(0)
	if replicas > 1 {
		backoff, restarts = 0, int64(retries)
	}
	// A group's deadline bounds the whole run: without rules the JobSet restarts on
	// any child failure, so a timeout would rerun retries more times before the set
	// failed. The rule fails the set on the first DeadlineExceeded; every other
	// failure keeps the restart budget.
	failurePolicy := map[string]any{"maxRestarts": restarts, "restartStrategy": "Recreate"}
	if replicas > 1 {
		failurePolicy["rules"] = []any{map[string]any{"action": "FailJobSet", "onJobFailureReasons": []any{"DeadlineExceeded"}}}
	}
	raw, err := runtime.DefaultUnstructuredConverter.ToUnstructured(&batch.JobTemplateSpec{
		ObjectMeta: meta.ObjectMeta{Finalizers: metadata.Finalizers},
		Spec: batch.JobSpec{
			Template: template, Parallelism: &replicas, Completions: &replicas,
			CompletionMode: ptr.To(batch.IndexedCompletion), BackoffLimit: ptr.To(backoff),
			ActiveDeadlineSeconds:   deadline,
			TTLSecondsAfterFinished: &finishedTTLSeconds,
		},
	})
	if err != nil {
		return nil, err
	}
	set := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": jobSetVersion, "kind": jobSetKind,
		"spec": map[string]any{
			"suspend":                 true,
			"network":                 network,
			"failurePolicy":           failurePolicy,
			"successPolicy":           map[string]any{"operator": "All", "targetReplicatedJobs": []any{"worker"}},
			"ttlSecondsAfterFinished": int64(finishedTTLSeconds),
			"replicatedJobs":          []any{map[string]any{"name": "worker", "replicas": int64(1), "template": raw}},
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
target="$3"
# A persistent target is reused only when its checkout still serves the request: the resolved
# origin matches, and the requested commit is HEAD or an ancestor of it — equal covers a fresh
# checkout, ancestor lets a DevPod user's own later commits survive stop/start and resize.
# An origin mismatch, a missing or unparseable HEAD (interrupted clone), or a HEAD unrelated
# to the requested commit sweeps the tree and clones fresh. The sweep never removes the
# target itself: on Jobs it is the source volume's mount point.
if [ "$(git -C "$target" config --get remote.origin.url 2>/dev/null)" = "$1" ] &&
  git -C "$target" merge-base --is-ancestor "$2" HEAD 2>/dev/null; then
  echo "checkout $1 reusable at $target; skipping clone"
  exit 0
fi
if [ -d "$target" ]; then
  find "$target" -mindepth 1 -maxdepth 1 -exec rm -rf -- {} +
else
  mkdir -p "$target"
fi
git -c http.followRedirects=false -c protocol.allow=never -c protocol.http.allow=always -c protocol.https.allow=always clone --no-checkout -- "$1" "$target"
git -C "$target" checkout --detach "$2"
if [ -f /git-patch/changes.patch ]; then
  git -C "$target" apply /git-patch/changes.patch
fi
`

func (m *Jobs) podTemplate(req api.SubmitJobRequest, f api.FlavorInfo, image string, inputs gitInputs, datasets []config.Dataset) core.PodTemplateSpec {
	security := &core.SecurityContext{AllowPrivilegeEscalation: ptr.To(false), Privileged: ptr.To(false),
		Capabilities: &core.Capabilities{Drop: []core.Capability{"ALL"}}}
	var volumes []core.Volume
	init := core.Container{Name: "git-clone", Image: m.cfg.Git.InitImage, SecurityContext: security,
		Command:      []string{"/bin/sh", "-c", cloneScript, "git-clone", req.Git.RepoURL, req.Git.CommitSHA, inputs.clone.target},
		VolumeMounts: []core.VolumeMount{{Name: inputs.clone.volume, MountPath: inputs.clone.initMount}},
	}
	if req.Git.Patch != "" {
		volumes = append(volumes, core.Volume{Name: "git-patch", VolumeSource: core.VolumeSource{ConfigMap: &core.ConfigMapVolumeSource{LocalObjectReference: core.LocalObjectReference{Name: inputs.name}}}})
		init.VolumeMounts = append(init.VolumeMounts, core.VolumeMount{Name: "git-patch", MountPath: "/git-patch", ReadOnly: true})
	}
	// The copy Secret and the vault mount are mutually exclusive by resolution: client Git
	// headers mint a copy Secret, otherwise a host binding mounts the vault Secret in place.
	// Only the vault source projects its keys: a vault secret carries arbitrary user keys.
	// The mount is optional only where a later start must survive a swept or unbound Secret
	// (DevPod restarts); a one-shot workload with a vanished credential blocks at pod start,
	// where the event names the missing Secret.
	if auth := inputs.auth; auth.token != "" || auth.vault != "" {
		source := core.SecretVolumeSource{DefaultMode: ptr.To(int32(0400))}
		switch {
		case auth.token != "":
			source.SecretName = inputs.name
		case auth.vault != "":
			source.SecretName = auth.vault
			source.Items = []core.KeyToPath{{Key: "username", Path: "username"}, {Key: "token", Path: "token"}}
		}
		if inputs.optionalAuth {
			source.Optional = ptr.To(true)
		}
		volumes = append(volumes, core.Volume{Name: "git-auth", VolumeSource: core.VolumeSource{Secret: &source}})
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
	if req.Git.RepoURL != "" && inputs.clone.mainMount != "" {
		volumes = append(volumes, core.Volume{Name: inputs.clone.volume, VolumeSource: core.VolumeSource{EmptyDir: &core.EmptyDirVolumeSource{}}})
		main.WorkingDir = inputs.clone.mainMount
		main.VolumeMounts = append(main.VolumeMounts, core.VolumeMount{Name: inputs.clone.volume, MountPath: main.WorkingDir})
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

func (m *Jobs) deleteObject(ctx context.Context, ns, name string, uid types.UID) error {
	opts := meta.DeleteOptions{Preconditions: &meta.Preconditions{UID: &uid}, PropagationPolicy: ptr.To(meta.DeletePropagationBackground)}
	return m.dynamic.Resource(JobSets).Namespace(ns).Delete(ctx, name, opts)
}
