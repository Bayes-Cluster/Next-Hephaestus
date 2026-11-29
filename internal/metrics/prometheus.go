package metrics

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	core "k8s.io/api/core/v1"
)

var promClient = &http.Client{Timeout: requestTimeout}

func (c Collector) prometheus(ctx context.Context, pod *core.Pod, now time.Time) (*api.MetricsSample, error) {
	match := fmt.Sprintf(`{namespace=%q,pod=%q,container!="",container!="POD"}`, pod.Namespace, pod.Name)
	cpu := "container_cpu_usage_seconds_total" + match
	memory := "container_memory_working_set_bytes" + match
	// A vector can hold an older scrape within the Prometheus lookback window.
	cpuMillis, cpuTime, err := c.containerMetrics(ctx, pod, "1000 * sum by (container)(rate("+cpu+"[2m]) and "+recent(cpu)+")", cpu, now)
	if err != nil {
		return nil, err
	}
	memoryBytes, memoryTime, err := c.containerMetrics(ctx, pod, "sum by (container)("+recent(memory)+")", memory, now)
	if err != nil {
		return nil, err
	}
	at := cpuTime
	if memoryTime.Before(at) {
		at = memoryTime
	}
	return &api.MetricsSample{Source: "prometheus", SampledAt: at, CPUMillicores: cpuMillis, MemoryBytes: memoryBytes}, nil
}

type promPoint struct {
	Metric map[string]string `json:"metric"`
	Value  []json.RawMessage `json:"value"`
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

func (c Collector) query(ctx context.Context, expression string, now time.Time) ([]promPoint, error) {
	args := url.Values{"query": {expression}, "time": {now.Format(time.RFC3339Nano)}}
	endpoint := strings.TrimRight(c.Config.PrometheusURL, "/") + "/api/v1/query?" + args.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	resp, err := promClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("Prometheus query: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("Prometheus query returned HTTP %d", resp.StatusCode)
	}
	var reply struct {
		Status   string   `json:"status"`
		Warnings []string `json:"warnings"`
		Data     struct {
			ResultType string      `json:"resultType"`
			Result     []promPoint `json:"result"`
		} `json:"data"`
	}
	err = json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&reply)
	if err != nil || reply.Status != "success" || len(reply.Warnings) > 0 || reply.Data.ResultType != "vector" ||
		len(reply.Data.Result) == 0 {
		return nil, errors.New("Prometheus query returned missing or invalid samples")
	}
	return reply.Data.Result, nil
}

func readPromMetric(points []promPoint, container string, now time.Time) (float64, time.Time, error) {
	var value *float64
	var at time.Time
	for _, point := range points {
		if point.Metric["container"] != container {
			continue
		}
		number, err := point.number(now)
		if err != nil {
			return 0, time.Time{}, err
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

func (p promPoint) number(now time.Time) (float64, error) {
	var epoch float64
	var rawValue string
	if len(p.Value) != 2 || json.Unmarshal(p.Value[0], &epoch) != nil || json.Unmarshal(p.Value[1], &rawValue) != nil {
		return 0, errors.New("invalid Prometheus sample format")
	}
	at := time.UnixMilli(int64(epoch * 1000)).UTC()
	value, err := strconv.ParseFloat(rawValue, 64)
	if err != nil || math.IsNaN(value) || math.IsInf(value, 0) || value < 0 || !fresh(at, now) {
		return 0, errors.New("Prometheus sample is invalid or stale")
	}
	return value, nil
}
