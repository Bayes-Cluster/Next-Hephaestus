package k8s

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/storage"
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
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/utils/ptr"
)

const (
	queueLabel    = "kueue.x-k8s.io/queue-name"
	flavorLabel   = "next-hephaestus.io/flavor"
	containerName = "pytorch"
)

var (
	PyTorchJobs = schema.GroupVersionResource{Group: "kubeflow.org", Version: "v1", Resource: "pytorchjobs"}
	commitSHA   = regexp.MustCompile(`^(?:[[:xdigit:]]{40}|[[:xdigit:]]{64})$`)
)

type Manager struct {
	reaperMu      sync.Mutex
	metricsIdle   map[devPodIdentity]idleObservation
	objectStorage *storage.S3
	dataStore     *store.Store
	syncImage     string
	storageMu     sync.RWMutex
	client        kubernetes.Interface
	dynamic       dynamic.Interface
	cfg           *config.Config
}

func New(client kubernetes.Interface, dynamic dynamic.Interface, cfg *config.Config) *Manager {
	return &Manager{client: client, dynamic: dynamic, cfg: cfg}
}

func invalid(format string, args ...any) error {
	return api.Error{Code: "INVALID_ARGUMENT", Message: fmt.Sprintf(format, args...)}
}

func randomName(prefix string) (string, error) {
	var b [10]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return fmt.Sprintf("%s%x", prefix, b), nil
}

func (m *Manager) SubmitJob(ctx context.Context, namespace string, groups []string, req api.SubmitJobRequest, token string) (api.JobInfo, error) {
	ctx, prefetch := collectPrefetch(ctx)
	m.storageMu.RLock()
	defer m.storageMu.RUnlock()
	if req.Kind == "" {
		req.Kind = api.KindJob
	}
	if req.Kind != api.KindJob && req.Kind != api.KindPyTorch {
		return api.JobInfo{}, invalid("kind must be job or pytorch")
	}
	if req.Name == "" {
		name, err := randomName("job-")
		if err != nil {
			return api.JobInfo{}, err
		}
		req.Name = name
	}
	// Training Operator adds a replica suffix to the name.
	maxName := 63
	if req.Kind == api.KindPyTorch {
		maxName = 45
	}
	if !config.IsLabel(req.Name) || len(req.Name) > maxName {
		return api.JobInfo{}, invalid("name must be an RFC 1123 label of at most %d characters", maxName)
	}
	workers := int32(1)
	if req.Distributed != nil {
		workers = req.Distributed.Workers
		if workers < 0 || (req.Kind == api.KindJob && workers > 1) {
			return api.JobInfo{}, invalid("invalid worker count for %s", req.Kind)
		}
	}
	catalog, err := store.ResolveCatalog(ctx, m.dataStore, m.cfg)
	if err != nil {
		return api.JobInfo{}, err
	}
	flavor, err := resolveFlavor(ctx, catalog.Flavors, req.Flavor, req.Kind)
	if err != nil {
		return api.JobInfo{}, err
	}
	image, err := resolveImage(catalog.Images, req.Image, false)
	if err != nil {
		return api.JobInfo{}, err
	}
	if len(req.Command) == 0 || strings.TrimSpace(req.Command[0]) == "" {
		return api.JobInfo{}, invalid("command is required")
	}
	token, err = m.gitToken(req.Git, token)
	if err != nil {
		return api.JobInfo{}, err
	}
	selected, err := m.datasets(ctx, groups, req.Datasets, req.Env)
	if err != nil {
		return api.JobInfo{}, err
	}
	inputName, err := randomName("heph-git-")
	if err != nil {
		return api.JobInfo{}, err
	}
	template := m.podTemplate(req, flavor, image.Image, inputName, token != "", selected)
	template.Annotations = rateAnnotations(catalog.Version, flavor, m.cfg.Billing.CardMemoryMiB)
	if err := m.applyStorage(ctx, namespace, groups, req.WorkloadStorage, flavor, req.Kind == api.KindPyTorch && workers > 0, &template.Spec); err != nil {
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
	if req.Kind == api.KindPyTorch {
		kind, version = "PyTorchJob", "kubeflow.org/v1"
	}
	labels := map[string]string{queueLabel: flavor.LocalQueue, flavorLabel: flavor.Name}
	template.Labels = map[string]string{managedLabel: managedValue, kindLabel: req.Kind, flavorLabel: flavor.Name, meterNameLabel: req.Name}
	metadata := meta.ObjectMeta{Name: req.Name, Namespace: namespace, Labels: labels, Annotations: template.Annotations}
	var object meta.Object
	if req.Kind == api.KindJob {
		job := &batch.Job{ObjectMeta: metadata, Spec: batch.JobSpec{
			Suspend: ptr.To(true), Template: template, BackoffLimit: ptr.To(int32(0)),
		}}
		object, err = m.client.BatchV1().Jobs(namespace).Create(ctx, job, meta.CreateOptions{})
	} else {
		template.Spec.Containers[0].Ports = []core.ContainerPort{{Name: "pytorchjob-port", ContainerPort: 23456}}
		raw, convErr := runtime.DefaultUnstructuredConverter.ToUnstructured(&template)
		if convErr != nil {
			return api.JobInfo{}, convErr
		}
		replica := func(count int32) map[string]any {
			return map[string]any{"replicas": int64(count), "restartPolicy": "Never", "template": runtime.DeepCopyJSON(raw)}
		}
		replicas := map[string]any{"Master": replica(1)}
		if workers > 0 {
			replicas["Worker"] = replica(workers)
		}
		job := &unstructured.Unstructured{Object: map[string]any{"apiVersion": version, "kind": kind,
			"spec": map[string]any{"runPolicy": map[string]any{"suspend": true, "cleanPodPolicy": "None"}, "pytorchReplicaSpecs": replicas},
		}}
		job.SetName(req.Name)
		job.SetNamespace(namespace)
		job.SetLabels(labels)
		job.SetAnnotations(template.Annotations)
		object, err = m.dynamic.Resource(PyTorchJobs).Namespace(namespace).Create(ctx, job, meta.CreateOptions{})
	}
	if err != nil {
		return api.JobInfo{}, err
	}

	err = m.createPrefetch(ctx, namespace, prefetch, version, kind, object)
	if err == nil {
		err = m.createGitInputs(ctx, namespace, inputName, req.Git.Patch, token, version, kind, object)
	}
	if err != nil {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		rollback := m.deleteObject(cleanup, namespace, req.Name, req.Kind, object.GetUID())
		return api.JobInfo{}, errors.Join(err, rollback)
	}
	return jobInfo(object, req.Kind, "Queued"), nil
}

func (m *Manager) createGitInputs(ctx context.Context, namespace, inputName, patch, token, version, kind string, object meta.Object) error {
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
		inputMeta.Labels = map[string]string{gitCredentialLabel: "true"}
		inputMeta.Annotations = map[string]string{gitCredentialExpiry: time.Now().UTC().Add(gitCredentialLifetime).Format(time.RFC3339)}
		_, err := m.client.CoreV1().Secrets(namespace).Create(ctx, &core.Secret{
			ObjectMeta: inputMeta, Immutable: ptr.To(true), Type: core.SecretTypeOpaque, Data: map[string][]byte{"token": []byte(token)},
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
		if f.Name == name {
			if !slices.Contains(f.SupportedKinds, kind) {
				return api.FlavorInfo{}, invalid("flavor %q does not support %q", name, kind)
			}
			return f, nil
		}
	}
	return api.FlavorInfo{}, invalid("flavor %q not found", name)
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

func (m *Manager) datasets(ctx context.Context, groups, names []string, env map[string]string) ([]config.Dataset, error) {
	allowed := map[string]config.Dataset{}
	for _, d := range m.cfg.TenantDatasets(ctx, groups) {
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

func (m *Manager) gitToken(git api.GitContext, token string) (string, error) {
	repo, err := url.Parse(git.RepoURL)
	if err != nil || repo.Hostname() == "" || (repo.Scheme != "https" && repo.Scheme != "http") || repo.User != nil || repo.RawQuery != "" || repo.Fragment != "" || repo.Path == "" ||
		!slices.Contains(m.cfg.Git.AllowedHosts, strings.ToLower(repo.Hostname())) {
		return "", invalid("git.repo_url must use HTTP(S) and an allowed Git host")
	}
	if !commitSHA.MatchString(git.CommitSHA) {
		return "", invalid("git.commit must be a full hexadecimal Git commit ID")
	}
	if len(git.Patch) > m.cfg.Server.MaxPatchBytes {
		return "", invalid("git.patch exceeds %d bytes", m.cfg.Server.MaxPatchBytes)
	}
	if !m.credentialHost(repo) {
		token = ""
	}
	return token, nil
}

func (m *Manager) credentialHost(repo *url.URL) bool {
	issuer, err := url.Parse(m.cfg.Auth.IssuerURL)
	if err == nil && strings.EqualFold(repo.Host, issuer.Host) && repo.Scheme == issuer.Scheme {
		return true
	}
	return repo.Scheme == "https" && (repo.Port() == "" || repo.Port() == "443") &&
		slices.Contains(m.cfg.Git.CredentialHosts, strings.ToLower(repo.Hostname()))
}

const cloneScript = `set -eu
export GIT_TERMINAL_PROMPT=0
export GIT_CONFIG_NOSYSTEM=1
export HOME=/tmp
if [ -f /git-auth/token ]; then
  cat > /tmp/heph-askpass <<'EOF'
#!/bin/sh
case "$1" in
  Username*) printf '%s\n' oauth2 ;;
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

func (m *Manager) podTemplate(req api.SubmitJobRequest, f api.FlavorInfo, image, inputName string, withToken bool, datasets []config.Dataset) core.PodTemplateSpec {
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

func (m *Manager) deleteObject(ctx context.Context, ns, name, kind string, uid types.UID) error {
	opts := meta.DeleteOptions{Preconditions: &meta.Preconditions{UID: &uid}, PropagationPolicy: ptr.To(meta.DeletePropagationBackground)}
	if kind == api.KindJob {
		return m.client.BatchV1().Jobs(ns).Delete(ctx, name, opts)
	}
	return m.dynamic.Resource(PyTorchJobs).Namespace(ns).Delete(ctx, name, opts)
}
