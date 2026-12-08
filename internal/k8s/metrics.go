package k8s

import (
	"context"
	"log/slog"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/metrics"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	"golang.org/x/sync/errgroup"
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
	if uid := api.ExpectedJobUID(ctx); uid != "" && job.UID != uid {
		return out, api.Error{Code: "CONFLICT", Message: "Job instance changed"}
	}
	results := make([]api.PodMetrics, len(job.Pods))
	group, queryCtx := errgroup.WithContext(ctx)
	group.SetLimit(4)
	for i, status := range job.Pods {
		group.Go(func() error {
			var pod *core.Pod
			var err error
			if m.workloadCache == nil || !m.workloadCache.pods.HasSynced() {
				pod, err = m.client.CoreV1().Pods(ns).Get(queryCtx, status.Name, meta.GetOptions{})
			} else {
				pod, err = cachedGet(m.workloadCache.pods, ns, status.Name, core.Resource("pods"),
					func(o any) *core.Pod { return o.(*core.Pod).DeepCopy() })
			}
			if apie.IsNotFound(err) {
				results[i] = api.PodMetrics{Pod: status.Name, Status: "unavailable"}
				return nil
			}
			if err != nil {
				return err
			}
			results[i] = m.podMetrics(queryCtx, pod)
			return nil
		})
	}
	if err := group.Wait(); err != nil {
		return out, err
	}
	out.Pods = results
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
