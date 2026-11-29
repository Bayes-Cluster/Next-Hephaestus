package metrics

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	core "k8s.io/api/core/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	dynfake "k8s.io/client-go/dynamic/fake"
)

func TestSamplePodFallsBackToKubernetes(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	pod := &core.Pod{
		ObjectMeta: meta.ObjectMeta{Namespace: "u-alice", Name: "worker", CreationTimestamp: meta.NewTime(now.Add(-5 * time.Minute))},
		Spec:       core.PodSpec{Containers: []core.Container{{Name: "main"}, {Name: "sidecar"}}},
	}
	prom := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer prom.Close()
	for _, tt := range []struct {
		name          string
		sampleAge     time.Duration
		missingCPU    bool
		noSidecarData bool
	}{
		{name: "valid", sampleAge: 30 * time.Second},
		{name: "stale", sampleAge: 3 * time.Minute},
		{name: "missing CPU", missingCPU: true},
		{name: "missing container", noSidecarData: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			sampledAt := now.Add(-tt.sampleAge)
			main := map[string]any{"cpu": "125m", "memory": "24Mi"}
			if tt.missingCPU {
				delete(main, "cpu")
			}
			containers := []any{map[string]any{"name": "main", "usage": main}}
			if !tt.noSidecarData {
				containers = append(containers, map[string]any{"name": "sidecar", "usage": map[string]any{"cpu": "25000000n", "memory": "8Mi"}})
			}
			obj := &unstructured.Unstructured{Object: map[string]any{
				"apiVersion": "metrics.k8s.io/v1beta1", "kind": "PodMetrics",
				"metadata": map[string]any{"namespace": pod.Namespace, "name": pod.Name}, "timestamp": sampledAt.Format(time.RFC3339),
				"window": "30s", "containers": containers,
			}}
			dynamic := dynfake.NewSimpleDynamicClient(runtime.NewScheme())
			if _, err := dynamic.Resource(podMetricsResource).Namespace(pod.Namespace).Create(t.Context(), obj, meta.CreateOptions{}); err != nil {
				t.Fatal(err)
			}
			collector := Collector{Config: config.Metrics{PrometheusURL: prom.URL}, Dynamic: dynamic}
			got, err := collector.SamplePod(t.Context(), pod, now)
			if tt.name != "valid" {
				if err == nil || got != nil {
					t.Fatalf("invalid metrics = %+v, %v", got, err)
				}
				return
			}
			if err != nil || got.Source != "metrics.k8s.io" || got.CPUMillicores != 150 || got.MemoryBytes != 32<<20 ||
				!got.SampledAt.Equal(sampledAt) || got.GPUUtilizationPercent != nil {
				t.Fatalf("metrics = %+v, %v", got, err)
			}
		})
	}
}

func TestPrometheusPodSampleUsesSourceTime(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	pod := &core.Pod{
		ObjectMeta: meta.ObjectMeta{Namespace: "u-alice", Name: "worker", CreationTimestamp: meta.NewTime(now.Add(-5 * time.Minute))},
		Spec:       core.PodSpec{Containers: []core.Container{{Name: "main"}}},
	}
	cpuAt, memAt := now.Add(-20*time.Second), now.Add(-30*time.Second)
	prom := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query().Get("query")
		if r.URL.Path != "/api/v1/query" || !strings.Contains(query, `namespace="u-alice",pod="worker"`) {
			t.Errorf("unexpected metrics request %s, query %s", r.URL.Path, query)
		}
		qty, sourceAt := "35", cpuAt
		if strings.Contains(query, "working_set") {
			qty, sourceAt = "33554432", memAt
		}
		fmt.Fprintf(w, `{"status":"success","data":{"resultType":"vector","result":[
			{"metric":{"container":"main"},"value":[%d,%q]},
			{"metric":{"container":"main","hephaestus_metric":"timestamp"},"value":[%d,"%d"]}
		]}}`, now.Unix(), qty, now.Unix(), sourceAt.Unix())
	}))
	defer prom.Close()
	got, err := (Collector{Config: config.Metrics{PrometheusURL: prom.URL}}).SamplePod(t.Context(), pod, now)
	if err != nil || got.Source != "prometheus" || got.CPUMillicores != 35 || got.MemoryBytes != 32<<20 || !got.SampledAt.Equal(memAt) {
		t.Fatalf("metrics = %+v, %v", got, err)
	}
}
