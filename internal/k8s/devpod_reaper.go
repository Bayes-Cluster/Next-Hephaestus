package k8s

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/metrics"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	apps "k8s.io/api/apps/v1"
	core "k8s.io/api/core/v1"
	apie "k8s.io/apimachinery/pkg/api/errors"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
)

type devPodIdentity struct {
	namespace string
	name      string
	uid       types.UID
}

type idleObservation struct {
	podUID       types.UID
	since        time.Time
	observedAt   time.Time
	sampledAt    time.Time
	lastActivity time.Time
	cpuThreshold float64
	gpuThreshold float64
}

func (m *DevPods) ReapIdleDevPods(ctx context.Context, now time.Time) error {
	m.reaperMu.Lock()
	defer m.reaperMu.Unlock()
	settings := m.dataStore.EffectiveSettings(ctx, m.cfg).Metrics
	previous := m.metricsIdle
	m.metricsIdle = make(map[devPodIdentity]idleObservation)
	client := m.client.AppsV1()
	list, err := client.Deployments(meta.NamespaceAll).List(ctx, meta.ListOptions{LabelSelector: devSelector.String()})
	if err != nil {
		return err
	}
	for i := range list.Items {
		d := &list.Items[i]
		if d.Annotations[devPodEventAnnotation] != "" {
			current, flushErr := m.observer.flushDevPodStop(ctx, m.dataStore, d)
			if flushErr != nil {
				if !apie.IsConflict(flushErr) && !apie.IsNotFound(flushErr) {
					err = errors.Join(err, flushErr)
				}
				continue
			}
			d = current
		}
		info := devInfo(d)
		minutes := info.IdleTimeoutMinutes
		if !strings.HasPrefix(d.Namespace, "u-") || d.Labels[devPodLabel] != d.Name || d.DeletionTimestamp != nil ||
			info.OnIdle != api.DevPodIdleStop || info.StopReason != "" || minutes <= 0 || minutes > 525600 || info.LastActiveAt.IsZero() {
			continue
		}
		timeout := time.Duration(minutes) * time.Minute
		lastActivity := info.LastActiveAt
		if settings.Collect() {
			identity := devPodIdentity{d.Namespace, d.Name, d.UID}
			observation, active := m.observeDevPod(ctx, d, info, previous[identity], now, settings)
			if active {
				if now.After(lastActivity) {
					touchDevPod(d, now)
					m.updateReapedDevPod(ctx, d)
				}
				continue
			}
			if observation.since.IsZero() {
				continue
			}
			m.metricsIdle[identity] = observation
			if observation.sampledAt.Sub(observation.since) < timeout {
				continue
			}
		} else if now.Sub(lastActivity) <= timeout {
			continue
		}
		markDevPodStop(d, stopIdle)
		current := m.updateReapedDevPod(ctx, d)
		if current != nil {
			if _, flushErr := m.observer.flushDevPodStop(ctx, m.dataStore, current); flushErr != nil && !apie.IsConflict(flushErr) && !apie.IsNotFound(flushErr) {
				err = errors.Join(err, flushErr)
			}
		}
	}
	return err
}

func (m *DevPods) observeDevPod(ctx context.Context, d *apps.Deployment, info api.DevPodInfo, previous idleObservation, now time.Time, settings config.Metrics) (idleObservation, bool) {
	pod, err := m.currentDevPod(ctx, d)
	if err != nil || pod == nil || pod.Status.Phase != core.PodRunning {
		slog.Debug("skip DevPod idle check without a current running pod", "namespace", d.Namespace, "name", d.Name, "error", err)
		return idleObservation{}, false
	}
	sample, err := m.observer.metricsCollector().SamplePod(ctx, pod, now)
	if err != nil {
		slog.Warn("skip DevPod idle check without metrics", "namespace", d.Namespace, "name", d.Name, "pod", pod.Name, "error", err)
		return idleObservation{}, false
	}
	gpu := sample.GPUUtilizationPercent
	if sample.CPUMillicores > settings.IdleCPUThreshold || gpu != nil && *gpu > settings.IdleGPUThreshold {
		return idleObservation{}, true
	}
	if metrics.RequestsGPU(pod) && gpu == nil {
		slog.Warn("skip DevPod idle check without GPU metrics", "namespace", d.Namespace, "name", d.Name, "pod", pod.Name)
		return idleObservation{}, false
	}
	if sample.SampledAt.Before(info.LastActiveAt) {
		return idleObservation{}, false
	}
	if previous.podUID != pod.UID || !previous.lastActivity.Equal(info.LastActiveAt) ||
		previous.cpuThreshold != settings.IdleCPUThreshold || previous.gpuThreshold != settings.IdleGPUThreshold ||
		now.Sub(previous.observedAt) > 2*m.cfg.Server.DevPodReaperInterval || sample.SampledAt.Before(previous.sampledAt) {
		previous = idleObservation{podUID: pod.UID, since: sample.SampledAt, lastActivity: info.LastActiveAt,
			cpuThreshold: settings.IdleCPUThreshold, gpuThreshold: settings.IdleGPUThreshold}
	}
	previous.observedAt = now
	previous.sampledAt = sample.SampledAt
	return previous, false
}

func (m *DevPods) updateReapedDevPod(ctx context.Context, d *apps.Deployment) *apps.Deployment {
	// Retain the list resource version so concurrent user activity or billing updates win.
	current, err := m.client.AppsV1().Deployments(d.Namespace).Update(ctx, d, meta.UpdateOptions{})
	if err != nil && !apie.IsConflict(err) && !apie.IsNotFound(err) {
		slog.Error("update DevPod from idle reaper", "namespace", d.Namespace, "name", d.Name, "error", err)
	}
	return current
}

func (m *DevPods) RunDevPodReaper(ctx context.Context) {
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
