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
	settings := m.dataStore.EffectiveSettings(ctx, m.cfg).Metrics
	list, listErr := m.client.AppsV1().Deployments(meta.NamespaceAll).List(ctx, meta.ListOptions{LabelSelector: devSelector.String()})
	if listErr != nil {
		return listErr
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
		if info.StopReason == stopDeleted {
			// A DevPod whose idle deletion is committed is garbage once its event is stored.
			err = errors.Join(err, m.collectDevPod(ctx, d))
			continue
		}
		// The runtime limit is a hard stop: it applies while the DevPod is busy and
		// whatever the idle policy or metric availability is.
		if info.StopReason == "" && reachedRuntimeLimit(d, info, now) {
			m.bindStoppingPod(ctx, d)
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
			err = errors.Join(err, m.deleteIdleDevPod(ctx, d))
			continue
		}
		m.bindStoppingPod(ctx, d)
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

// deleteIdleDevPod commits the deletion with a stop under the version the reaper
// decided on. The stop takes the DevPod from its user at once, and the marker it
// leaves on the Deployment is the durable record of the event it owes: whichever
// replica leads writes it next and then garbage-collects the stopped Deployment.
// devpod.idle_deleted therefore never describes a DevPod that survived, and never
// dies with the leader that deleted it.
func (m *DevPods) deleteIdleDevPod(ctx context.Context, d *apps.Deployment) error {
	m.bindStoppingPod(ctx, d)
	markDevPodStop(d, stopDeleted)
	current, err := m.client.AppsV1().Deployments(d.Namespace).Update(ctx, d, meta.UpdateOptions{})
	switch {
	case err == nil:
	case apie.IsConflict(err), apie.IsNotFound(err):
		// Activity or a removal won against the reaper's decision: nothing here deleted the DevPod.
		return nil
	default:
		// The outcome is unknown; the next pass reads it off the Deployment.
		return err
	}
	return m.collectDevPod(ctx, current)
}

// collectDevPod removes a DevPod whose idle deletion is committed, once the event
// it still owes is stored. A refused write leaves the stopped Deployment, and with
// it the event, to the next pass.
func (m *DevPods) collectDevPod(ctx context.Context, d *apps.Deployment) error {
	if d.Annotations[devPodEventAnnotation] != "" {
		if err := m.observer.recordDevPodStop(ctx, m.dataStore, d); err != nil {
			return err
		}
	}
	// The removal goes by the instance, never by whoever holds its name.
	err := m.client.AppsV1().Deployments(d.Namespace).Delete(ctx, d.Name, meta.DeleteOptions{
		Preconditions: &meta.Preconditions{UID: &d.UID}, PropagationPolicy: ptr.To(meta.DeletePropagationBackground)})
	if apie.IsConflict(err) || apie.IsNotFound(err) {
		// Already gone, or the instance no longer holds the name: nothing is left to collect.
		return nil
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
