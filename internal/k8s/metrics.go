package k8s

import (
	"context"
	"log/slog"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/metrics"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	core "k8s.io/api/core/v1"
	apie "k8s.io/apimachinery/pkg/api/errors"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func (m *Observer) metricsCollector() metrics.Collector {
	return metrics.Collector{Config: m.cfg.Metrics, Dynamic: m.dynamic}
}

func (m *Observer) DevPodMetrics(ctx context.Context, ns, name string) (api.WorkloadMetrics, error) {
	out := api.WorkloadMetrics{Name: name, Pods: []api.PodMetrics{}}
	d, err := m.devPods.devDeployment(ctx, ns, name)
	if err != nil || devStopReason(d) != "" {
		return out, err
	}
	pod, err := m.devPods.currentDevPod(ctx, d)
	if err != nil || pod == nil {
		return out, err
	}
	out.Pods = append(out.Pods, m.podMetrics(ctx, pod))
	return out, nil
}

func (m *Observer) JobMetrics(ctx context.Context, ns, name string) (api.WorkloadMetrics, error) {
	out := api.WorkloadMetrics{Name: name, Pods: []api.PodMetrics{}}
	job, err := m.jobs.GetJob(ctx, ns, name)
	if err != nil {
		return out, err
	}
	for _, status := range job.Pods {
		pod, err := m.client.CoreV1().Pods(ns).Get(ctx, status.Name, meta.GetOptions{})
		if apie.IsNotFound(err) {
			out.Pods = append(out.Pods, api.PodMetrics{Pod: status.Name, Status: "unavailable"})
			continue
		}
		if err != nil {
			return out, err
		}
		out.Pods = append(out.Pods, m.podMetrics(ctx, pod))
	}
	return out, nil
}

func (m *Observer) podMetrics(ctx context.Context, pod *core.Pod) api.PodMetrics {
	out := api.PodMetrics{Pod: pod.Name, Status: "unavailable"}
	if !m.cfg.Metrics.Collect() {
		out.Status = "disabled"
		return out
	}
	if pod.DeletionTimestamp != nil || pod.Status.Phase != core.PodRunning {
		return out
	}
	sample, err := m.metricsCollector().SamplePod(ctx, pod, time.Now())
	if err != nil {
		slog.Debug("pod metrics unavailable", "namespace", pod.Namespace, "pod", pod.Name, "error", err)
		return out
	}
	out.Sample, out.Status = sample, "available"
	return out
}
