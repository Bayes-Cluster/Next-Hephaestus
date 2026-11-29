package k8s

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/tenant"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	apps "k8s.io/api/apps/v1"
	core "k8s.io/api/core/v1"
	apie "k8s.io/apimachinery/pkg/api/errors"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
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
)

var devSelector = labels.Set{managedLabel: managedValue, kindLabel: api.KindDevPod}

func (m *Manager) CreateDevPod(ctx context.Context, ns string, groups []string, req api.CreateDevPodRequest) (api.DevPodInfo, error) {
	ctx, prefetch := collectPrefetch(ctx)
	m.storageMu.RLock()
	defer m.storageMu.RUnlock()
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
	f, err := m.flavor(ctx, req.Flavor, api.KindDevPod)
	if err != nil {
		return api.DevPodInfo{}, err
	}
	img, err := m.resolveImage(req.Image, true)
	if err != nil {
		return api.DevPodInfo{}, err
	}
	datasets, err := m.datasets(ctx, groups, req.Datasets, req.Env)
	if err != nil {
		return api.DevPodInfo{}, err
	}
	minutes := req.IdleTimeoutMinutes
	switch {
	case minutes < 0:
		return api.DevPodInfo{}, invalid("idle_timeout_minutes must be non-negative")
	case minutes == 0:
		minutes = m.cfg.Server.DevPodIdleTimeoutMinutes
	default:
		minutes = min(minutes, m.cfg.Server.DevPodMaxIdleTimeoutMinutes)
	}
	command := []string{"/bin/sh", "-c", "exec sleep infinity"}
	if len(img.DevPodCommand) > 0 {
		command = slices.Clone(img.DevPodCommand)
	}
	t := m.podTemplate(api.SubmitJobRequest{Env: req.Env, Command: command, WorkloadStorage: req.WorkloadStorage}, f, img.Image, "", false, datasets)
	if err := m.applyStorage(ctx, ns, groups, req.WorkloadStorage, f, false, &t.Spec); err != nil {
		return api.DevPodInfo{}, err
	}
	t.Spec.RestartPolicy = core.RestartPolicyAlways
	t.Spec.EnableServiceLinks = ptr.To(false)
	t.Spec.TerminationGracePeriodSeconds = ptr.To(int64(5))
	ports := req.Ports
	if len(ports) == 0 {
		ports = img.DefaultPorts
	}
	seen := map[int]bool{}
	for _, p := range ports {
		if p < 1024 || p > 65535 || seen[p] {
			return api.DevPodInfo{}, invalid("ports must be unique integers between 1024 and 65535")
		}
		seen[p] = true
		t.Spec.Containers[0].Ports = append(t.Spec.Containers[0].Ports, core.ContainerPort{ContainerPort: int32(p)})
	}
	selector := labels.Set{managedLabel: managedValue, kindLabel: api.KindDevPod, devPodLabel: req.Name}
	t.Labels = labels.Merge(selector, labels.Set{flavorLabel: f.Name, meterNameLabel: req.Name})
	d, err := m.client.AppsV1().Deployments(ns).Create(ctx, &apps.Deployment{
		ObjectMeta: meta.ObjectMeta{Name: req.Name, Labels: labels.Merge(selector, labels.Set{flavorLabel: f.Name, queueLabel: f.LocalQueue}),
			Annotations: map[string]string{lastActive: time.Now().UTC().Format(time.RFC3339Nano), idleTimeout: strconv.Itoa(minutes)}},
		Spec: apps.DeploymentSpec{Replicas: ptr.To(int32(1)), Selector: &meta.LabelSelector{MatchLabels: selector},
			Strategy: apps.DeploymentStrategy{Type: apps.RecreateDeploymentStrategyType}, Template: t},
	}, meta.CreateOptions{})
	if err != nil {
		return api.DevPodInfo{}, err
	}
	if err := m.createPrefetch(ctx, ns, prefetch, "apps/v1", "Deployment", d); err != nil {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		rollback := m.client.AppsV1().Deployments(ns).Delete(cleanup, d.Name, meta.DeleteOptions{Preconditions: &meta.Preconditions{UID: &d.UID}})
		return api.DevPodInfo{}, errors.Join(err, rollback)
	}
	return devInfo(d), nil
}

func devInfo(d *apps.Deployment) api.DevPodInfo {
	out := api.DevPodInfo{Name: d.Name, Flavor: d.Labels[flavorLabel], Queue: d.Labels[queueLabel], Status: "Queued",
		Ports: []int{}, CreatedAt: d.CreationTimestamp.Time}
	out.LastActiveAt, _ = time.Parse(time.RFC3339Nano, d.Annotations[lastActive])
	out.IdleTimeoutMinutes, _ = strconv.Atoi(d.Annotations[idleTimeout])
	if len(d.Spec.Template.Spec.Containers) > 0 {
		c := &d.Spec.Template.Spec.Containers[0]
		out.Image = c.Image
		for _, p := range c.Ports {
			out.Ports = append(out.Ports, int(p.ContainerPort))
		}
	}
	if ptr.Deref(d.Spec.Replicas, 1) == 0 {
		out.Status = "Stopped"
	}
	return out
}

func (m *Manager) devDeployment(ctx context.Context, ns, name string) (*apps.Deployment, error) {
	if !config.IsLabel(name) {
		return nil, invalid("invalid DevPod name")
	}
	d, err := m.client.AppsV1().Deployments(ns).Get(ctx, name, meta.GetOptions{})
	if err == nil && (!devSelector.AsSelector().Matches(labels.Set(d.Labels)) || d.Labels[devPodLabel] != name || d.DeletionTimestamp != nil) {
		return nil, apie.NewNotFound(apps.Resource("deployments"), name)
	}
	return d, err
}

func (m *Manager) ListDevPods(ctx context.Context, ns string) ([]api.DevPodInfo, error) {
	items, err := m.client.AppsV1().Deployments(ns).List(ctx, meta.ListOptions{LabelSelector: devSelector.String()})
	if err != nil {
		return nil, err
	}
	out := make([]api.DevPodInfo, 0, len(items.Items))
	for i := range items.Items {
		d := &items.Items[i]
		if d.DeletionTimestamp != nil {
			continue
		}
		info, err := m.describeDevPod(ctx, ns, d, true)
		if err != nil {
			return nil, err
		}
		out = append(out, info)
	}
	slices.SortFunc(out, func(a, b api.DevPodInfo) int { return strings.Compare(a.Name, b.Name) })
	return out, nil
}

func (m *Manager) GetDevPod(ctx context.Context, ns, name string) (api.DevPodInfo, error) {
	d, err := m.devDeployment(ctx, ns, name)
	if err != nil {
		return api.DevPodInfo{}, err
	}
	return m.describeDevPod(ctx, ns, d, true)
}

func (m *Manager) describeDevPod(ctx context.Context, ns string, d *apps.Deployment, admission bool) (api.DevPodInfo, error) {
	out := devInfo(d)
	if out.Status == "Stopped" {
		return out, nil
	}
	opts := meta.ListOptions{LabelSelector: labels.Set{devPodLabel: d.Name}.String()}
	sets, err := m.client.AppsV1().ReplicaSets(ns).List(ctx, opts)
	if err != nil {
		return out, err
	}
	pods, err := m.client.CoreV1().Pods(ns).List(ctx, opts)
	if err != nil {
		return out, err
	}
	var pod *core.Pod
	for i := range pods.Items {
		p := &pods.Items[i]
		if p.DeletionTimestamp != nil || !slices.ContainsFunc(sets.Items, func(rs apps.ReplicaSet) bool {
			return meta.IsControlledBy(p, &rs) && meta.IsControlledBy(&rs, d)
		}) {
			continue
		}
		if pod == nil || pod.CreationTimestamp.Before(&p.CreationTimestamp) {
			pod = p
		}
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
	if admission {
		ws, err := m.dynamic.Resource(tenant.KueueResource(m.cfg.Tenant.KueueAPIVersion, "workloads")).Namespace(ns).List(ctx, meta.ListOptions{})
		if err != nil && !apie.IsNotFound(err) {
			return out, err
		}
		if ws != nil {
			for _, w := range ws.Items {
				for _, owner := range w.GetOwnerReferences() {
					if owner.Kind == "Pod" && owner.Name == pod.Name && owner.UID == pod.UID {
						out.Admission = admissionStatus(w)
					}
				}
			}
		}
	}
	switch pod.Status.Phase {
	case core.PodRunning:
		out.Status = "Running"
	case core.PodFailed:
		out.Status = "Failed"
	default:
		if len(pod.Spec.SchedulingGates) == 0 {
			out.Status = "Pending"
		}
	}
	return out, nil
}

func (m *Manager) DeleteDevPod(ctx context.Context, ns, name string) error {
	d, err := m.devDeployment(ctx, ns, name)
	if err != nil {
		return err
	}
	return m.client.AppsV1().Deployments(ns).Delete(ctx, name, meta.DeleteOptions{Preconditions: &meta.Preconditions{UID: &d.UID},
		PropagationPolicy: ptr.To(meta.DeletePropagationBackground)})
}

// OpenDevPod checks port authorization before resuming or touching a Deployment.
func (m *Manager) OpenDevPod(ctx context.Context, ns, name string, port int) (pod string, touch func(context.Context) error, err error) {
	d, err := m.devDeployment(ctx, ns, name)
	if err != nil {
		return "", nil, err
	}
	if port != 0 && !slices.Contains(devInfo(d).Ports, port) {
		return "", nil, api.Error{Code: "FORBIDDEN", Message: "port was not declared on this DevPod"}
	}
	update := func(ctx context.Context, resume bool) error {
		return retry.RetryOnConflict(retry.DefaultRetry, func() error {
			current, err := m.devDeployment(ctx, ns, name)
			if err != nil {
				return err
			}
			if current.UID != d.UID {
				return apie.NewNotFound(apps.Resource("deployments"), name)
			}
			stopped := ptr.Deref(current.Spec.Replicas, 1) == 0
			if stopped {
				if !resume {
					return api.Error{Code: "NOT_READY", Message: "DevPod is stopped"}
				}
				current.Spec.Replicas = ptr.To(int32(1))
			}
			now := time.Now().UTC()
			if current.Annotations == nil {
				current.Annotations = map[string]string{}
			}
			if !stopped && now.Sub(devInfo(current).LastActiveAt) < 10*time.Second {
				return nil
			}
			current.Annotations[lastActive] = now.Format(time.RFC3339Nano)
			_, err = m.client.AppsV1().Deployments(ns).Update(ctx, current, meta.UpdateOptions{})
			return err
		})
	}
	if err := update(ctx, true); err != nil {
		return "", nil, err
	}
	if ptr.Deref(d.Spec.Replicas, 1) == 0 {
		return "", nil, api.Error{Code: "NOT_READY", Message: "DevPod is resuming"}
	}
	info, err := m.describeDevPod(ctx, ns, d, false)
	if err != nil {
		return "", nil, err
	}
	if info.Status != "Running" {
		return "", nil, api.Error{Code: "NOT_READY", Message: "DevPod is " + info.Status}
	}
	return info.PodName, func(ctx context.Context) error { return update(ctx, false) }, nil
}

func (m *Manager) ReapIdleDevPods(ctx context.Context, now time.Time) error {
	client := m.client.AppsV1()
	list, err := client.Deployments(meta.NamespaceAll).List(ctx, meta.ListOptions{LabelSelector: devSelector.String()})
	if err != nil {
		return err
	}
	for i := range list.Items {
		d := &list.Items[i]
		info := devInfo(d)
		minutes := info.IdleTimeoutMinutes
		if !strings.HasPrefix(d.Namespace, "u-") || d.Labels[devPodLabel] != d.Name || d.DeletionTimestamp != nil ||
			info.Status == "Stopped" || minutes <= 0 || minutes > 525600 || info.LastActiveAt.IsZero() ||
			now.Sub(info.LastActiveAt) <= time.Duration(minutes)*time.Minute {
			continue
		}
		d.Spec.Replicas = ptr.To(int32(0))
		// The list resource version prevents scaling down a concurrently touched Deployment.
		if _, err := client.Deployments(d.Namespace).Update(ctx, d, meta.UpdateOptions{}); err != nil && !apie.IsConflict(err) && !apie.IsNotFound(err) {
			slog.Error("scale down idle DevPod", "namespace", d.Namespace, "name", d.Name, "error", err)
		}
	}
	return nil
}

func (m *Manager) RunDevPodReaper(ctx context.Context) {
	ticker := time.NewTicker(m.cfg.Server.DevPodReaperInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			if err := m.ReapIdleDevPods(ctx, now); err != nil && ctx.Err() == nil {
				slog.Error("reap DevPods", "error", err)
			}
		}
	}
}
