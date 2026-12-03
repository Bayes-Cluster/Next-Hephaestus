package k8s

import (
	"context"
	"encoding/json"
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
	"k8s.io/utils/ptr"
)

const idleObservationAnnotation = "next-hephaestus.io/idle-observation"

type idleObservation struct {
	PodUID       types.UID `json:"podUID"`
	Since        time.Time `json:"since"`
	ObservedAt   time.Time `json:"observedAt"`
	SampledAt    time.Time `json:"sampledAt"`
	LastActivity time.Time `json:"lastActivity"`
	CPUThreshold float64   `json:"cpuThreshold"`
	GPUThreshold float64   `json:"gpuThreshold"`
}

func (m *DevPods) ReapIdleDevPods(ctx context.Context, now time.Time) error {
	m.reaperMu.Lock()
	defer m.reaperMu.Unlock()
	var err error
	// Events for idle deletions an earlier pass could not write.
	retried := m.unrecorded
	m.unrecorded = nil
	for _, d := range retried {
		err = errors.Join(err, m.recordIdleDeleted(ctx, d))
	}
	settings := m.dataStore.EffectiveSettings(ctx, m.cfg).Metrics
	client := m.client.AppsV1()
	list, listErr := client.Deployments(meta.NamespaceAll).List(ctx, meta.ListOptions{LabelSelector: devSelector.String()})
	if listErr != nil {
		return errors.Join(err, listErr)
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
		if !strings.HasPrefix(d.Namespace, "u-") || d.Labels[devPodLabel] != d.Name || d.DeletionTimestamp != nil {
			continue
		}
		// The runtime limit is a hard stop: it applies while the DevPod is busy and
		// whatever the idle policy or metric availability is.
		if info.StopReason == "" && reachedRuntimeLimit(d, info, now) {
			markDevPodStop(d, stopRuntime)
			if current := m.updateReapedDevPod(ctx, d); current != nil {
				if _, flushErr := m.observer.flushDevPodStop(ctx, m.dataStore, current); flushErr != nil && !apie.IsConflict(flushErr) && !apie.IsNotFound(flushErr) {
					err = errors.Join(err, flushErr)
				}
			}
			continue
		}
		encoded := d.Annotations[idleObservationAnnotation]
		delete(d.Annotations, idleObservationAnnotation)
		minutes := info.IdleTimeoutMinutes
		if info.OnIdle == api.DevPodIdleOff || info.StopReason != "" || minutes <= 0 || minutes > 525600 || info.LastActiveAt.IsZero() {
			if encoded != "" {
				m.updateReapedDevPod(ctx, d)
			}
			continue
		}
		timeout := time.Duration(minutes) * time.Minute
		lastActivity := info.LastActiveAt
		if settings.Collect() {
			var previous idleObservation
			if json.Unmarshal([]byte(encoded), &previous) != nil {
				previous = idleObservation{}
			}
			observation, active := m.observeDevPod(ctx, d, info, previous, now, settings)
			if active {
				if now.After(lastActivity) {
					touchDevPod(d, now)
				}
				if now.After(lastActivity) || encoded != "" {
					m.updateReapedDevPod(ctx, d)
				}
				continue
			}
			if observation.Since.IsZero() {
				if encoded != "" {
					m.updateReapedDevPod(ctx, d)
				}
				continue
			}
			if observation.SampledAt.Sub(observation.Since) < timeout {
				raw, marshalErr := json.Marshal(observation)
				if marshalErr != nil {
					err = errors.Join(err, marshalErr)
					continue
				}
				d.Annotations[idleObservationAnnotation] = string(raw)
				m.updateReapedDevPod(ctx, d)
				continue
			}
		} else if now.Sub(lastActivity) <= timeout {
			if encoded != "" {
				m.updateReapedDevPod(ctx, d)
			}
			continue
		}
		if info.OnIdle == api.DevPodIdleDelete {
			// A conflict is the guard rejecting a deletion that raced with user activity.
			if deleteErr := m.deleteIdleDevPod(ctx, d); deleteErr != nil && !apie.IsConflict(deleteErr) && !apie.IsNotFound(deleteErr) {
				err = errors.Join(err, deleteErr)
			}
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

func reachedRuntimeLimit(d *apps.Deployment, info api.DevPodInfo, now time.Time) bool {
	if info.MaxRuntimeMinutes <= 0 || info.MaxRuntimeMinutes > 525600 {
		return false
	}
	start, err := time.Parse(time.RFC3339Nano, d.Annotations[startedAt])
	return err == nil && now.Sub(start) >= time.Duration(info.MaxRuntimeMinutes)*time.Minute
}

// deleteIdleDevPod deletes before recording, so devpod.idle_deleted never
// describes a DevPod that survived.
func (m *DevPods) deleteIdleDevPod(ctx context.Context, d *apps.Deployment) error {
	// The list resource version rejects a deletion that races with user activity.
	if err := m.client.AppsV1().Deployments(d.Namespace).Delete(ctx, d.Name, meta.DeleteOptions{
		Preconditions:     &meta.Preconditions{UID: &d.UID, ResourceVersion: &d.ResourceVersion},
		PropagationPolicy: ptr.To(meta.DeletePropagationBackground)}); err != nil {
		return err
	}
	// An instance is deleted once, so unlike a stop the event keeps no per-attempt identity.
	return m.recordIdleDeleted(ctx, &apps.Deployment{ObjectMeta: meta.ObjectMeta{
		Namespace: d.Namespace, Name: d.Name, UID: d.UID, Annotations: map[string]string{devPodEventAnnotation: api.DevPodIdleDelete}}})
}

// recordIdleDeleted holds a refused event write for a later pass: the Deployment
// is already gone, so nothing else is left to remember the deletion.
func (m *DevPods) recordIdleDeleted(ctx context.Context, d *apps.Deployment) error {
	if err := m.observer.recordDevPodStop(ctx, m.dataStore, d); err != nil {
		m.unrecorded = append(m.unrecorded, d)
		return err
	}
	return nil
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
	if previous.Since.IsZero() || previous.PodUID != pod.UID || !previous.LastActivity.Equal(info.LastActiveAt) ||
		previous.CPUThreshold != settings.IdleCPUThreshold || previous.GPUThreshold != settings.IdleGPUThreshold ||
		now.Before(previous.ObservedAt) || now.Sub(previous.ObservedAt) > 2*m.cfg.Server.DevPodReaperInterval || sample.SampledAt.Before(previous.SampledAt) {
		previous = idleObservation{PodUID: pod.UID, Since: sample.SampledAt, LastActivity: info.LastActiveAt,
			CPUThreshold: settings.IdleCPUThreshold, GPUThreshold: settings.IdleGPUThreshold}
	}
	previous.ObservedAt = now
	previous.SampledAt = sample.SampledAt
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
