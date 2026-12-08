package metrics

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strings"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	promapi "github.com/prometheus/client_golang/api"
	promv1 "github.com/prometheus/client_golang/api/prometheus/v1"
	"github.com/prometheus/common/model"
	"golang.org/x/sync/errgroup"
	core "k8s.io/api/core/v1"
)

var promClient = &http.Client{Timeout: requestTimeout, Transport: boundedPrometheusTransport{}}

func (c Collector) prometheus(ctx context.Context, pod *core.Pod, now time.Time) (*api.MetricsSample, error) {
	match := fmt.Sprintf(`{namespace=%q,pod=%q,container!="",container!="POD"}`, pod.Namespace, pod.Name)
	cpu := "container_cpu_usage_seconds_total" + match
	memory := "container_memory_working_set_bytes" + match
	// The two queries are independent: run them concurrently. The goroutines carry their
	// errors in the captured variables, so Wait itself cannot fail; an error from the CPU
	// query wins when both fail, keeping the original reporting order.
	group, queried := errgroup.WithContext(ctx)
	var cpuMillis, memoryBytes float64
	var cpuTime, memoryTime time.Time
	var cpuErr, memoryErr error
	group.Go(func() error {
		// A vector can hold an older scrape within the Prometheus lookback window.
		cpuMillis, cpuTime, cpuErr = c.containerMetrics(queried, pod, "1000 * sum by (container)(rate("+cpu+"[2m]) and "+recent(cpu)+")", cpu, now)
		return nil
	})
	group.Go(func() error {
		memoryBytes, memoryTime, memoryErr = c.containerMetrics(queried, pod, "sum by (container)("+recent(memory)+")", memory, now)
		return nil
	})
	_ = group.Wait()
	if cpuErr != nil {
		return nil, cpuErr
	}
	if memoryErr != nil {
		return nil, memoryErr
	}
	at := cpuTime
	if memoryTime.Before(at) {
		at = memoryTime
	}
	return &api.MetricsSample{Source: "prometheus", SampledAt: at, CPUMillicores: cpuMillis, MemoryBytes: memoryBytes}, nil
}

func (c Collector) containerMetrics(ctx context.Context, pod *core.Pod, values, selector string, now time.Time) (float64, time.Time, error) {
	points, err := c.query(ctx, withSourceTime(values, "min by (container)("+sourceTime(selector)+")"), now)
	if err != nil {
		return 0, time.Time{}, err
	}
	var sum float64
	var first time.Time
	for _, container := range pod.Spec.Containers {
		value, at, err := readPromMetric(points, container.Name, now)
		if err != nil || at.Before(pod.CreationTimestamp.Time) {
			return 0, time.Time{}, errors.New("missing or stale Prometheus container metrics")
		}
		sum += value
		if first.IsZero() || at.Before(first) {
			first = at
		}
	}
	if first.IsZero() || math.IsInf(sum, 0) {
		return 0, time.Time{}, errors.New("missing or invalid Prometheus pod metrics")
	}
	return sum, first, nil
}

func sourceTime(selector string) string {
	at := "timestamp(" + selector + ")"
	return fmt.Sprintf("(%s and (time() - %s <= %d))", at, at, int(maxSampleAge.Seconds()))
}

func recent(selector string) string {
	return "(" + selector + " and " + sourceTime(selector) + ")"
}

func withSourceTime(values, timestamps string) string {
	return fmt.Sprintf(`(%s) or label_replace(%s, "hephaestus_metric", "timestamp", "", "")`, values, timestamps)
}

func gpuQuery(pod *core.Pod) string {
	match := fmt.Sprintf("{namespace=%q,pod=%q}", pod.Namespace, pod.Name)
	legacy := fmt.Sprintf("{namespace_name=%q,pod_name=%q}", pod.Namespace, pod.Name)
	selectors := []string{
		"DCGM_FI_DEV_GPU_UTIL" + match,
		"DCGM_FI_DEV_GPU_UTIL_RATIO" + match,
		"hami_container_device_utilization_ratio" + match,
		"hami_container_core_util" + legacy,
	}
	values := make([]string, len(selectors))
	times := make([]string, len(selectors))
	for i, selector := range selectors {
		value := recent(selector)
		if strings.HasPrefix(selector, "DCGM_FI_DEV_GPU_UTIL_RATIO") {
			value = "100 * " + value
		}
		// Preserve equally labeled series from different exporters in the union.
		values[i] = fmt.Sprintf(`label_replace(%s, "hephaestus_gpu_source", "%d", "", "")`, value, i)
		times[i] = fmt.Sprintf(`label_replace(%s, "hephaestus_gpu_source", "%d", "", "")`, sourceTime(selector), i)
	}
	return withSourceTime("max("+strings.Join(values, " or ")+")", "min("+strings.Join(times, " or ")+")")
}

type boundedPrometheusTransport struct{}

func (boundedPrometheusTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := http.DefaultTransport.RoundTrip(req)
	if err == nil {
		resp.Body = struct {
			io.Reader
			io.Closer
		}{io.LimitReader(resp.Body, 1<<20), resp.Body}
	}
	return resp, err
}

func (c Collector) query(ctx context.Context, expression string, now time.Time) (model.Vector, error) {
	client, err := promapi.NewClient(promapi.Config{Address: c.Config.PrometheusURL, Client: promClient})
	if err != nil {
		return nil, err
	}
	value, warnings, err := promv1.NewAPI(client).Query(ctx, expression, now)
	if err != nil {
		return nil, fmt.Errorf("Prometheus query: %w", err)
	}
	points, ok := value.(model.Vector)
	if !ok || len(points) == 0 || len(warnings) > 0 {
		return nil, errors.New("Prometheus query returned missing or invalid samples")
	}
	return points, nil
}

func readPromMetric(points model.Vector, container string, now time.Time) (float64, time.Time, error) {
	var value *float64
	var at time.Time
	for _, point := range points {
		if point == nil || string(point.Metric["container"]) != container {
			continue
		}
		number := float64(point.Value)
		if math.IsNaN(number) || math.IsInf(number, 0) || number < 0 || !fresh(point.Timestamp.Time(), now) {
			return 0, time.Time{}, errors.New("Prometheus sample is invalid or stale")
		}
		switch point.Metric["hephaestus_metric"] {
		case "timestamp":
			if !at.IsZero() {
				return 0, time.Time{}, errors.New("duplicate Prometheus sample timestamp")
			}
			at = time.UnixMilli(int64(number * 1000)).UTC()
		case "":
			if value != nil {
				return 0, time.Time{}, errors.New("duplicate Prometheus sample value")
			}
			value = &number
		}
	}
	if value == nil || !fresh(at, now) {
		return 0, time.Time{}, errors.New("Prometheus sample is missing or stale")
	}
	return *value, at, nil
}
