package metrics

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	core "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
)

const (
	requestTimeout = 3 * time.Second
	maxSampleAge   = 2 * time.Minute
)

var podMetricsResource = schema.GroupVersionResource{Group: "metrics.k8s.io", Version: "v1beta1", Resource: "pods"}

type Collector struct {
	Config  config.Metrics
	Dynamic dynamic.Interface
}

// SamplePod returns CPU and memory from a single source, with optional pod-scoped GPU usage.
func (c Collector) SamplePod(ctx context.Context, pod *core.Pod, now time.Time) (*api.MetricsSample, error) {
	var sample *api.MetricsSample
	var promErr error
	if c.Config.PrometheusURL != "" {
		sample, promErr = c.prometheus(ctx, pod, now)
	}
	if sample == nil {
		k8sSample, err := c.kubernetes(ctx, pod, now)
		if err != nil {
			return nil, errors.Join(promErr, err)
		}
		sample = k8sSample
	}
	if c.Config.PrometheusURL != "" && RequestsGPU(pod) {
		points, err := c.query(ctx, gpuQuery(pod), now)
		if err != nil {
			return sample, nil
		}
		gpu, at, err := readPromMetric(points, "", now)
		if err == nil && !at.Before(pod.CreationTimestamp.Time) {
			util := math.Min(gpu, 100)
			sample.GPUUtilizationPercent = &util
			if at.Before(sample.SampledAt) {
				sample.SampledAt = at
			}
		}
	}
	return sample, nil
}

func RequestsGPU(pod *core.Pod) bool {
	for _, container := range pod.Spec.Containers {
		for name, qty := range container.Resources.Requests {
			if (name == "nvidia.com/gpu" || strings.HasPrefix(string(name), "nvidia.com/mig-")) && qty.Sign() > 0 {
				return true
			}
		}
	}
	return false
}

func fresh(at, now time.Time) bool {
	return !at.Before(now.Add(-maxSampleAge)) && !at.After(now.Add(15*time.Second))
}

func (c Collector) kubernetes(ctx context.Context, pod *core.Pod, now time.Time) (*api.MetricsSample, error) {
	if c.Dynamic == nil {
		return nil, errors.New("Kubernetes pod metrics unavailable")
	}
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	obj, err := c.Dynamic.Resource(podMetricsResource).Namespace(pod.Namespace).Get(ctx, pod.Name, meta.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("Kubernetes pod metrics: %w", err)
	}
	rawTime, _, _ := unstructured.NestedString(obj.Object, "timestamp")
	at, err := time.Parse(time.RFC3339Nano, rawTime)
	if err != nil || !fresh(at, now) || at.Before(pod.CreationTimestamp.Time) {
		return nil, errors.New("Kubernetes pod metrics timestamp is missing or stale")
	}
	containers, _, err := unstructured.NestedSlice(obj.Object, "containers")
	if err != nil || len(containers) == 0 {
		return nil, errors.New("Kubernetes pod metrics have no container samples")
	}
	sample := &api.MetricsSample{Source: "metrics.k8s.io", SampledAt: at}
	names := make(map[string]bool, len(containers))
	for _, item := range containers {
		container, ok := item.(map[string]any)
		if !ok {
			return nil, errors.New("invalid Kubernetes container sample")
		}
		name, _, _ := unstructured.NestedString(container, "name")
		if name == "" || names[name] {
			return nil, errors.New("invalid Kubernetes container sample name")
		}
		names[name] = true
		cpu, err := usage(container, "cpu")
		if err != nil {
			return nil, err
		}
		memory, err := usage(container, "memory")
		if err != nil {
			return nil, err
		}
		sample.CPUMillicores += 1000 * cpu
		sample.MemoryBytes += memory
	}
	for _, c := range pod.Spec.Containers {
		if !names[c.Name] {
			return nil, fmt.Errorf("Kubernetes pod metrics missing a sample for container %s", c.Name)
		}
	}
	return sample, nil
}

func usage(container map[string]any, unit string) (float64, error) {
	raw, _, _ := unstructured.NestedString(container, "usage", unit)
	qty, err := resource.ParseQuantity(raw)
	if err != nil || qty.Sign() < 0 {
		return 0, fmt.Errorf("invalid Kubernetes container %s usage", unit)
	}
	value := qty.AsApproximateFloat64()
	if math.IsInf(value, 0) {
		return 0, fmt.Errorf("Kubernetes container %s usage is out of range", unit)
	}
	return value, nil
}
