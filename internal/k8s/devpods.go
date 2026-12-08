package k8s

import (
	"context"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/store"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	"github.com/google/uuid"
	apps "k8s.io/api/apps/v1"
	core "k8s.io/api/core/v1"
	apie "k8s.io/apimachinery/pkg/api/errors"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/retry"
	"k8s.io/utils/ptr"
)

const (
	managedLabel = "next-hephaestus.io/managed-by"
	managedValue = "next-hephaestus"
	kindLabel    = "next-hephaestus.io/kind"
	devPodLabel  = "next-hephaestus.io/devpod"
	lastActive   = "next-hephaestus.io/last-active"
	idleTimeout  = "next-hephaestus.io/idle-timeout-minutes"
	idleAction   = "next-hephaestus.io/idle-action"
	stopReason   = "next-hephaestus.io/stop-reason"
	maxRuntime   = "next-hephaestus.io/max-runtime-minutes"
	startedAt    = "next-hephaestus.io/started-at"
	// devPorts carries the preview port whitelist as a comma-separated list, so
	// UpdateDevPod can swap it without touching the pod template, which would
	// recreate the pod under the Recreate strategy.
	devPorts = "next-hephaestus.io/devpod-ports"
	// gitPath names the workspace path the create-time clone filled in, so
	// DevPodInfo can point at it after any restart.
	gitPathAnnotation = "next-hephaestus.io/git-path"
	stopIdle          = "idle"
	stopManual        = "manual"
	stopBilling       = "billing_hold"
	stopRuntime       = "max_runtime"
	// stopDeleted is the reaper's commit of an idle deletion. It is never served:
	// such a Deployment is stopped, invisible to its user, and only garbage-collected.
	stopDeleted = "idle_deleted"
)

var devSelector = labels.Set{managedLabel: managedValue, kindLabel: api.KindDevPod}

// validDevPodPorts applies the create-time port rules to an update: unique integers
// between 1024 and 65535. An empty list clears the whitelist.
func validDevPodPorts(ports []int) ([]int, error) {
	seen := map[int]bool{}
	for _, p := range ports {
		if p < 1024 || p > 65535 || seen[p] {
			return nil, invalid("ports must be unique integers between 1024 and 65535")
		}
		seen[p] = true
	}
	return ports, nil
}

func encodeDevPodPorts(ports []int) string {
	parts := make([]string, len(ports))
	for i, p := range ports {
		parts[i] = strconv.Itoa(p)
	}
	return strings.Join(parts, ",")
}

// parseDevPodPorts decodes the devPorts annotation. An empty string is no ports.
func parseDevPodPorts(raw string) ([]int, error) {
	if raw == "" {
		return []int{}, nil
	}
	parts := strings.Split(raw, ",")
	out := make([]int, 0, len(parts))
	for _, part := range parts {
		p, err := strconv.Atoi(part)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, nil
}

func (m *DevPods) CreateDevPod(ctx context.Context, ns string, req api.CreateDevPodRequest, token string, username ...string) (api.DevPodInfo, error) {
	var prefetch []core.Secret
	defer m.lockTenantStorage(ns, false)()
	group, err := requestGroup(ctx)
	if err != nil {
		return api.DevPodInfo{}, err
	}
	if req.Name == "" {
		name, err := randomName("dev-")
		if err != nil {
			return api.DevPodInfo{}, err
		}
		req.Name = name
	}
	if !config.IsLabel(req.Name) {
		return api.DevPodInfo{}, invalid("invalid DevPod name")
	}
	var git api.GitContext
	if req.Git != nil {
		git = *req.Git
		if git.Patch != "" {
			return api.DevPodInfo{}, invalid("a DevPod clone takes a clean checkout; git.patch is not supported")
		}
		if git.RepoURL == "" {
			if git.CommitSHA != "" {
				return api.DevPodInfo{}, invalid("git.commit requires git.repo_url")
			}
			git = api.GitContext{}
		}
		if git.RepoURL != "" && !ptr.Deref(req.MountWorkspace, true) {
			return api.DevPodInfo{}, invalid("a DevPod clone needs the workspace mount; set mount_workspace or drop git")
		}
	}
	settings := m.dataStore.EffectiveSettings(ctx, m.cfg)
	var auth gitAuth
	if git.RepoURL != "" {
		git, auth, err = m.jobs.gitCloneInput(ctx, &settings, git, token, ns)
		if err != nil {
			return api.DevPodInfo{}, err
		}
		token = auth.token
	} else {
		token = ""
	}
	catalog, err := store.ResolveCatalog(ctx, m.dataStore, m.cfg)
	if err != nil {
		return api.DevPodInfo{}, err
	}
	f, err := resolveFlavor(ctx, catalog.Flavors, req.Flavor, api.KindDevPod)
	if err != nil {
		return api.DevPodInfo{}, err
	}
	img, err := resolveImage(catalog.Images, launchImage(catalog.Images, req.Image), true)
	if err != nil {
		return api.DevPodInfo{}, err
	}
	datasets, err := m.jobs.datasets(ctx, req.Datasets, req.Env)
	if err != nil {
		return api.DevPodInfo{}, err
	}
	action := req.OnIdle
	if action == "" {
		action = api.DevPodIdleStop
	}
	minutes, err := idleMinutes(settings.Server, action, req.IdleTimeoutMinutes)
	if err != nil {
		return api.DevPodInfo{}, err
	}
	runtime, err := runtimeMinutes(settings.Server, req.MaxRuntimeMinutes)
	if err != nil {
		return api.DevPodInfo{}, err
	}
	command := []string{"/bin/sh", "-c", "exec sleep infinity"}
	if len(img.DevPodCommand) > 0 {
		command = slices.Clone(img.DevPodCommand)
	}
	inputs := gitInputs{clone: gitCloneSpec{target: path.Join("/workspace", "devpods", req.Name), initMount: "/workspace", volume: "workspace", reuse: true}, optionalAuth: true}
	if git.RepoURL != "" {
		inputName, err := randomName("heph-git-")
		if err != nil {
			return api.DevPodInfo{}, err
		}
		inputs.name, inputs.auth = inputName, auth
	}
	t := m.jobs.podTemplate(api.SubmitJobRequest{Env: req.Env, Command: command, WorkloadStorage: req.WorkloadStorage, Git: git}, f, img.Image, inputs, datasets)
	if err := m.storage.applyStorage(ctx, settings.Server, ns, req.WorkloadStorage, f, false, &t.Spec, &prefetch); err != nil {
		return api.DevPodInfo{}, err
	}
	t.Spec.RestartPolicy = core.RestartPolicyAlways
	t.Spec.EnableServiceLinks = ptr.To(false)
	t.Spec.TerminationGracePeriodSeconds = ptr.To(int64(5))
	ports := req.Ports
	if len(ports) == 0 {
		ports = img.DefaultPorts
	}
	if _, err := validDevPodPorts(ports); err != nil {
		return api.DevPodInfo{}, err
	}
	for _, p := range ports {
		t.Spec.Containers[0].Ports = append(t.Spec.Containers[0].Ports, core.ContainerPort{ContainerPort: int32(p)})
	}
	selector := labels.Set{managedLabel: managedValue, kindLabel: api.KindDevPod, devPodLabel: req.Name}
	// The group label reaches the Pods, where metering reads it.
	t.Labels = labels.Merge(selector, labels.Set{flavorLabel: f.Name, meterNameLabel: req.Name, groupLabel: group.ID})
	t.Annotations = rateAnnotations(catalog.Version, f, m.cfg.Billing.CardMemoryMiB)
	// One timestamp anchors both the idle and runtime clocks.
	now := time.Now().UTC().Format(time.RFC3339Nano)
	annotations := map[string]string{lastActive: now, startedAt: now, idleAction: action, idleTimeout: strconv.Itoa(minutes),
		maxRuntime: strconv.Itoa(runtime), stopReason: "", devPorts: encodeDevPodPorts(ports)}
	for key, value := range t.Annotations {
		annotations[key] = value
	}
	annotations[cloneConfigAnnotation] = encodeCloneConfig(api.WorkloadCloneConfig{
		Image: req.Image, Bindings: req.Bindings, Datasets: req.Datasets, Mounts: req.Mounts,
	})
	if git.RepoURL != "" {
		annotations[gitPathAnnotation] = inputs.clone.target
	}
	var finalizers []string
	if m.historyStore != nil {
		finalizers = []string{historyFinalizer}
		t.Finalizers = finalizers
		key := uuid.NewString()
		if t.Annotations == nil {
			t.Annotations = map[string]string{}
		}
		t.Annotations[historyOwnerKey] = key
		annotations[historyOwnerKey] = key
	}
	d, err := m.client.AppsV1().Deployments(ns).Create(ctx, &apps.Deployment{
		ObjectMeta: meta.ObjectMeta{Name: req.Name, Namespace: ns, Labels: labels.Merge(selector, labels.Set{flavorLabel: f.Name, groupLabel: group.ID, queueLabel: config.QueueName(group.ID)}),
			Annotations: annotations, Finalizers: finalizers},
		Spec: apps.DeploymentSpec{Replicas: ptr.To(int32(1)), Selector: &meta.LabelSelector{MatchLabels: selector},
			Strategy: apps.DeploymentStrategy{Type: apps.RecreateDeploymentStrategyType}, Template: t},
	}, meta.CreateOptions{})
	if err != nil {
		return api.DevPodInfo{}, err
	}
	err = m.transfers.createPrefetch(ctx, ns, prefetch, "apps/v1", "Deployment", d)
	// The clone inputs live with the Deployment: a client-header credential lands in a
	// workload-owned Secret the credential sweeper removes after its hour, and the DevPod's
	// optional mount keeps later starts working without it.
	if err == nil && inputs.name != "" && auth.token != "" {
		err = m.jobs.createGitInputs(ctx, ns, inputs.name, "", auth.token, "apps/v1", "Deployment", d, username...)
	}
	if err != nil {
		return api.DevPodInfo{}, rollbackSubmission(ctx, err, func(cleanup context.Context) error {
			return m.client.AppsV1().Deployments(ns).Delete(cleanup, d.Name, meta.DeleteOptions{Preconditions: &meta.Preconditions{UID: &d.UID}})
		})
	}
	m.recordJob(ctx, d, false)
	return devInfo(d), nil
}

func idleMinutes(settings config.Server, action string, minutes int) (int, error) {
	if minutes < 0 {
		return 0, invalid("idle_timeout_minutes must be non-negative")
	}
	switch action {
	case api.DevPodIdleOff:
		return 0, nil
	case api.DevPodIdleStop, api.DevPodIdleDelete:
		if minutes == 0 {
			minutes = settings.DevPodIdleTimeoutMinutes
		}
		return min(minutes, settings.DevPodMaxIdleTimeoutMinutes), nil
	default:
		return 0, invalid("on_idle must be stop, delete, or off")
	}
}

// runtimeMinutes resolves the running-time limit in minutes. Zero follows the platform
// default, a negative value turns the limit off explicitly, and a positive value is capped by
// the platform limit.
func runtimeMinutes(settings config.Server, minutes int) (int, error) {
	if minutes < 0 {
		return -1, nil
	}
	if minutes == 0 {
		minutes = settings.DevPodMaxRuntimeMinutes
	}
	if minutes == 0 {
		return 0, nil
	}
	return min(minutes, settings.DevPodMaxRuntimeLimitMinutes), nil
}

// devDeploymentStatus derives what a DevPod's Deployment says on its own, without its pods:
// Queued before the first ready replica, Stopped for a stop reason, and Running while replicas
// are ready and observed. History records see only the Deployment, so the result stays
// non-terminal. describeDevPod refines it with the pod phase; the reconcilers of
// modifyDevPod and CreateDevPod report it as is.
func devDeploymentStatus(d *apps.Deployment) string {
	if devStopReason(d) != "" {
		return "Stopped"
	}
	if d.Status.ReadyReplicas > 0 && d.Status.ObservedGeneration >= d.Generation {
		return "Running"
	}
	return "Queued"
}

func devInfo(d *apps.Deployment) api.DevPodInfo {
	out := api.DevPodInfo{CloneConfig: decodeCloneConfig(d.Annotations), Name: d.Name, UID: string(d.UID), Group: d.Labels[groupLabel], Flavor: d.Labels[flavorLabel], Queue: d.Labels[queueLabel],
		GitPath: d.Annotations[gitPathAnnotation], Ports: []int{}, CreatedAt: d.CreationTimestamp.Time}
	out.LastActiveAt, _ = time.Parse(time.RFC3339Nano, d.Annotations[lastActive])
	out.StartedAt, _ = time.Parse(time.RFC3339Nano, d.Annotations[startedAt])
	out.StopReason = devStopReason(d)
	out.OnIdle = d.Annotations[idleAction]
	if out.OnIdle == "" {
		out.OnIdle = api.DevPodIdleStop
	}
	out.IdleTimeoutMinutes, _ = strconv.Atoi(d.Annotations[idleTimeout])
	out.MaxRuntimeMinutes, _ = strconv.Atoi(d.Annotations[maxRuntime])
	if len(d.Spec.Template.Spec.Containers) > 0 {
		c := &d.Spec.Template.Spec.Containers[0]
		out.Image = c.Image
		for _, p := range c.Ports {
			out.Ports = append(out.Ports, int(p.ContainerPort))
		}
	}
	// The annotation is the live whitelist: an update rewrites it without a template
	// change. Deployments created before it existed only declare ports on the template,
	// and an undecodable value falls back the same way.
	if raw, ok := d.Annotations[devPorts]; ok {
		if ports, err := parseDevPodPorts(raw); err == nil {
			out.Ports = ports
		}
	}
	out.Status = devDeploymentStatus(d)
	return out
}

// deployment returns the Deployment that serves the DevPod unless it is on its
// way out of the cluster.
func (m *DevPods) deployment(ctx context.Context, ns, name string) (*apps.Deployment, error) {
	if !config.IsLabel(name) {
		return nil, invalid("invalid DevPod name")
	}
	d, err := m.client.AppsV1().Deployments(ns).Get(ctx, name, meta.GetOptions{})
	if err == nil && (!devSelector.AsSelector().Matches(labels.Set(d.Labels)) || d.Labels[devPodLabel] != name || d.DeletionTimestamp != nil) {
		return nil, apie.NewNotFound(apps.Resource("deployments"), name)
	}
	return d, err
}

// devDeployment returns the DevPod as its user finds it. One whose idle deletion
// the reaper committed is as good as gone, so nothing can wake or change it.
func (m *DevPods) devDeployment(ctx context.Context, ns, name string) (*apps.Deployment, error) {
	d, err := m.deployment(ctx, ns, name)
	if err == nil && devStopReason(d) == stopDeleted {
		return nil, apie.NewNotFound(apps.Resource("deployments"), name)
	}
	return d, err
}

func (m *DevPods) ListDevPods(ctx context.Context, ns string) ([]api.DevPodInfo, error) {
	items, err := m.listDeployments(ctx, ns, meta.ListOptions{LabelSelector: devSelector.String()})
	if err != nil {
		return nil, err
	}
	out := make([]api.DevPodInfo, 0, len(items.Items))
	admissions := m.devPodAdmissions(ctx, ns)
	for i := range items.Items {
		d := &items.Items[i]
		if d.DeletionTimestamp != nil || devStopReason(d) == stopDeleted {
			continue
		}
		info, err := m.describeDevPod(ctx, d, admissions)
		if err != nil {
			return nil, err
		}
		out = append(out, info)
	}
	slices.SortFunc(out, func(a, b api.DevPodInfo) int { return strings.Compare(a.Name, b.Name) })
	return out, nil
}

func (m *DevPods) GetDevPod(ctx context.Context, ns, name string) (api.DevPodInfo, error) {
	d, err := m.devDeployment(ctx, ns, name)
	if err != nil {
		return api.DevPodInfo{}, err
	}
	return m.describeDevPod(ctx, d, m.devPodAdmissions(ctx, ns))
}

type devPodIdentity struct {
	name string
	uid  types.UID
}

func (m *DevPods) devPodAdmissions(ctx context.Context, ns string) func() (map[devPodIdentity]*api.AdmissionInfo, error) {
	return sync.OnceValues(func() (map[devPodIdentity]*api.AdmissionInfo, error) {
		if m.dynamic == nil {
			return nil, nil
		}
		ws, err := m.listDynamic(ctx, m.workloadResource(), ns, meta.ListOptions{})
		if apie.IsNotFound(err) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		admissions := make(map[devPodIdentity]*api.AdmissionInfo)
		for _, w := range ws.Items {
			for _, owner := range w.GetOwnerReferences() {
				if owner.Kind == "Pod" {
					admissions[devPodIdentity{owner.Name, owner.UID}] = admissionStatus(w)
				}
			}
		}
		return admissions, nil
	})
}

func (m *DevPods) describeDevPod(ctx context.Context, d *apps.Deployment, admissions func() (map[devPodIdentity]*api.AdmissionInfo, error)) (api.DevPodInfo, error) {
	out := devInfo(d)
	if out.Status == "Stopped" {
		return out, nil
	}
	pod, err := m.findDevPod(ctx, d, admissions != nil, false)
	if err != nil {
		return out, err
	}
	if pod == nil {
		for _, c := range d.Status.Conditions {
			if c.Type == apps.DeploymentReplicaFailure && c.Status == core.ConditionTrue {
				out.Status = "Failed"
			}
		}
		return out, nil
	}
	out.PodName = pod.Name
	if admissions != nil {
		byPod, err := admissions()
		if err != nil {
			return out, err
		}
		out.Admission = byPod[devPodIdentity{pod.Name, pod.UID}]
	}
	switch pod.Status.Phase {
	case core.PodRunning:
		out.Status = "Pending"
		for _, condition := range pod.Status.Conditions {
			if condition.Type == core.PodReady && condition.Status == core.ConditionTrue {
				out.Status = "Running"
				break
			}
		}
	case core.PodFailed:
		out.Status = "Failed"
	default:
		if len(pod.Spec.SchedulingGates) == 0 {
			out.Status = "Pending"
		}
	}
	return out, nil
}

func (m *DevPods) DevPodLogPods(ctx context.Context, ns, name string) ([]string, error) {
	d, err := m.devDeployment(ctx, ns, name)
	if err != nil {
		return nil, err
	}
	pod, err := m.currentDevPod(ctx, d)
	if err != nil {
		return nil, err
	}
	if pod == nil {
		return nil, api.Error{Code: "NOT_FOUND", Message: "DevPod has no pod"}
	}
	return []string{pod.Name}, nil
}

func (m *DevPods) currentDevPod(ctx context.Context, d *apps.Deployment) (*core.Pod, error) {
	return m.findDevPod(ctx, d, false, false)
}

func (m *DevPods) findDevPod(ctx context.Context, d *apps.Deployment, cached, requireUniqueActive bool) (*core.Pod, error) {
	opts := meta.ListOptions{LabelSelector: labels.Set{devPodLabel: d.Name}.String()}
	listSets := m.listReplicaSets
	listPods := m.listPods
	if !cached {
		listSets = func(ctx context.Context, ns string, opts meta.ListOptions) (*apps.ReplicaSetList, error) {
			return m.client.AppsV1().ReplicaSets(ns).List(ctx, opts)
		}
		listPods = func(ctx context.Context, ns string, opts meta.ListOptions) (*core.PodList, error) {
			return m.client.CoreV1().Pods(ns).List(ctx, opts)
		}
	}
	sets, err := listSets(ctx, d.Namespace, opts)
	if err != nil {
		return nil, err
	}
	pods, err := listPods(ctx, d.Namespace, opts)
	if err != nil {
		return nil, err
	}
	var pod *core.Pod
	for i := range pods.Items {
		p := &pods.Items[i]
		if requireUniqueActive && (p.Status.Phase == core.PodFailed || p.Status.Phase == core.PodSucceeded) {
			continue
		}
		if p.DeletionTimestamp != nil || !slices.ContainsFunc(sets.Items, func(rs apps.ReplicaSet) bool {
			return meta.IsControlledBy(p, &rs) && meta.IsControlledBy(&rs, d)
		}) {
			continue
		}
		if requireUniqueActive && pod != nil {
			return nil, nil
		}
		if pod == nil || pod.CreationTimestamp.Before(&p.CreationTimestamp) {
			pod = p
		}
	}
	return pod, nil
}

// DeleteDevPod removes a DevPod for good, retaining its workspace. The removal is
// pinned to the instance and the version it read, so it cannot overtake an idle
// deletion the reaper commits in between: the API server refuses it, and the retry
// finds the DevPod already deleted. That removal is then the garbage collection of
// the idle deletion, whose event was established by the reaper's stop and is
// written here first.
func (m *DevPods) DeleteDevPod(ctx context.Context, ns, name, expectedUID string) error {
	var uid types.UID
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		d, err := m.deployment(ctx, ns, name)
		if err != nil {
			return err
		}
		if expectedUID != "" && expectedUID != string(d.UID) || uid != "" && uid != d.UID {
			return api.Error{Code: "CONFLICT", Message: "DevPod instance changed. Reopen the DevPod to continue."}
		}
		uid = d.UID
		if devStopReason(d) == stopDeleted {
			if err := m.observer.recordDevPodStop(ctx, m.dataStore, d); err != nil {
				return err
			}
		}
		return m.client.AppsV1().Deployments(ns).Delete(ctx, name, meta.DeleteOptions{
			Preconditions:     &meta.Preconditions{UID: &d.UID, ResourceVersion: &d.ResourceVersion},
			PropagationPolicy: ptr.To(meta.DeletePropagationBackground)})
	})
}

// OpenDevPod checks port authorization before resuming or touching a Deployment.
func (m *DevPods) OpenDevPod(ctx context.Context, ns, name string, port int) (pod string, touch func(context.Context) error, err error) {
	d, err := m.devDeployment(ctx, ns, name)
	if err != nil {
		return "", nil, err
	}
	update := func(ctx context.Context, resume bool) (*apps.Deployment, bool, error) {
		waking := false
		current, err := m.changeDevPod(ctx, d, func(current *apps.Deployment) (bool, error) {
			waking = false
			g, err := m.checkDevPodBilling(ctx, current, false)
			if err != nil {
				return false, err
			}
			if port != 0 && !slices.Contains(devInfo(current).Ports, port) {
				return false, api.Error{Code: "FORBIDDEN", Message: "port was not declared on this DevPod"}
			}
			switch devStopReason(current) {
			case stopManual:
				return false, api.Error{Code: "DEV_POD_STOPPED", Message: "DevPod was stopped manually. Run heph dev start " + name + " to resume."}
			case stopRuntime:
				return false, api.Error{Code: "DEV_POD_STOPPED", Message: "DevPod reached its maximum runtime. Run heph dev start " + name + " to resume."}
			case stopIdle:
				if !resume {
					return false, api.Error{Code: "NOT_READY", Message: "DevPod is idle-stopped"}
				}
				// Waking a stopped DevPod is lifecycle activity an archived group refuses;
				// waking is the only path here that starts consumption again.
				if err := archivedGroup(g); err != nil {
					return false, err
				}
				startDevPodRun(current, time.Now())
				waking = true
			}
			now := time.Now().UTC()
			if !waking && now.Sub(devInfo(current).LastActiveAt) < 10*time.Second {
				return false, nil
			}
			touchDevPod(current, now)
			return true, nil
		})
		return current, waking, err
	}
	current, waking, err := update(ctx, true)
	if err != nil {
		return "", nil, err
	}
	if waking {
		m.refreshPrefetchManifests(ctx, d)
		return "", nil, api.Error{Code: "NOT_READY", Message: "DevPod is resuming"}
	}
	info, err := m.describeDevPod(ctx, current, nil)
	if err != nil {
		return "", nil, err
	}
	if info.Status != "Running" {
		return "", nil, api.Error{Code: "NOT_READY", Message: "DevPod is " + info.Status}
	}
	return info.PodName, func(ctx context.Context) error { _, _, err := update(ctx, false); return err }, nil
}

// refreshPrefetchManifests rewrites a just-started DevPod's prefetch manifests without
// failing the start: the periodic refresh skips stopped DevPods, so the wake itself must
// hand the new pod's init containers fresh presigned URLs.
func (m *DevPods) refreshPrefetchManifests(ctx context.Context, d *apps.Deployment) {
	if m.transfers == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	m.transfers.refreshDevPodPrefetch(ctx, d.Namespace, d.UID)
}

func devStopReason(d *apps.Deployment) string {
	if d.Annotations[stopReason] == stopBilling || d.Annotations[stopReason] == stopDeleted {
		// A hold and a committed idle deletion stand whatever the replicas say.
		return d.Annotations[stopReason]
	}
	if ptr.Deref(d.Spec.Replicas, 1) != 0 {
		return ""
	}
	switch d.Annotations[stopReason] {
	case stopIdle, stopRuntime:
		return d.Annotations[stopReason]
	}
	// Legacy zero-replica Deployments lack any reliable reason for the stop.
	return stopManual
}

const historyStoppedAt = "next-hephaestus.io/stopped-at"
const historyStoppedPod = "next-hephaestus.io/stopped-pod-uid"

func (m *DevPods) bindStoppingPod(ctx context.Context, d *apps.Deployment) {
	if m.historyStore == nil || devStopReason(d) != "" {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	delete(d.Annotations, historyStoppedPod)
	if pod, err := m.findDevPod(ctx, d, false, true); err == nil && pod != nil {
		if d.Annotations == nil {
			d.Annotations = map[string]string{}
		}
		d.Annotations[historyStoppedPod] = string(pod.UID)
	}
}

func setDevStopReason(d *apps.Deployment, reason string) {
	if d.Annotations == nil {
		d.Annotations = map[string]string{}
	}
	if reason != "" && d.Annotations[stopReason] != reason {
		d.Annotations[historyStoppedAt] = time.Now().UTC().Format(time.RFC3339Nano)
		d.Annotations[historyStoppedAt+"-reason"] = reason
	}
	d.Annotations[stopReason] = reason
	d.Spec.Replicas = ptr.To(int32(0))
	if reason == "" {
		delete(d.Annotations, historyStoppedPod)
		d.Spec.Replicas = ptr.To(int32(1))
	}
}

// startDevPodRun wakes a DevPod and restarts its running-time clock.
func startDevPodRun(d *apps.Deployment, now time.Time) {
	setDevStopReason(d, "")
	touchDevPod(d, now)
	if d.Annotations == nil {
		d.Annotations = map[string]string{}
	}
	d.Annotations[startedAt] = now.UTC().Format(time.RFC3339Nano)
}

func touchDevPod(d *apps.Deployment, now time.Time) {
	if d.Annotations == nil {
		d.Annotations = map[string]string{}
	}
	d.Annotations[lastActive] = now.UTC().Format(time.RFC3339Nano)
}

func (m *DevPods) changeDevPod(ctx context.Context, d *apps.Deployment, change func(*apps.Deployment) (bool, error)) (current *apps.Deployment, err error) {
	err = retry.RetryOnConflict(retry.DefaultRetry, func() error {
		current, err = m.devDeployment(ctx, d.Namespace, d.Name)
		if err != nil {
			return err
		}
		if current.UID != d.UID {
			return apie.NewNotFound(apps.Resource("deployments"), d.Name)
		}
		update, changeErr := change(current)
		if changeErr == nil && update {
			current, changeErr = m.client.AppsV1().Deployments(d.Namespace).Update(ctx, current, meta.UpdateOptions{})
		}
		return changeErr
	})
	return current, err
}
