package k8s

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	apps "k8s.io/api/apps/v1"
	core "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/utils/ptr"
)

func TestDevPodReaperRequiresContinuousIdleSamples(t *testing.T) {
	tests := []struct {
		name      string
		samples   []string
		gpu       bool
		wantIdle  bool
		wantTouch bool
	}{
		{name: "CPU activity", samples: []string{"active", "active", "active"}, wantTouch: true},
		{name: "GPU activity", samples: []string{"gpu", "gpu", "gpu"}, gpu: true, wantTouch: true},
		{name: "missing GPU", samples: []string{"low", "low", "low"}, gpu: true},
		{name: "missing pod samples", samples: []string{"missing", "missing", "missing"}},
		{name: "failed scrapes", samples: []string{"error", "error", "error"}},
		{name: "gap clears evidence", samples: []string{"low", "missing", "low"}},
		{name: "confirmed idle", samples: []string{"low", "low", "low"}, wantIdle: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg, err := config.Load("../../configs/server.example.yaml")
			if err != nil {
				t.Fatal(err)
			}
			now := time.Now().UTC().Truncate(time.Second)
			sample := ""
			sampleTime := now
			metrics := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				q := r.FormValue("query")
				if sample == "error" {
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
				isGPU := strings.Contains(q, "DCGM_FI_DEV_GPU_UTIL")
				if sample == "missing" || isGPU && sample != "gpu" {
					fmt.Fprint(w, `{"status":"success","data":{"resultType":"vector","result":[]}}`)
					return
				}
				value := "0"
				if isGPU {
					value = "80"
				} else if sample == "active" && strings.Contains(q, "cpu_usage") {
					value = "500"
				}
				container := "workload"
				if isGPU {
					container = ""
				}
				fmt.Fprintf(w, `{"status":"success","data":{"resultType":"vector","result":[
					{"metric":{"container":%q},"value":[%d,%q]},
					{"metric":{"container":%q,"hephaestus_metric":"timestamp"},"value":[%d,"%d"]}
				]}}`, container, sampleTime.Unix(), value, container, sampleTime.Unix(), sampleTime.Unix())
			}))
			defer metrics.Close()
			cfg.Metrics.PrometheusURL = metrics.URL
			cfg.Metrics.Enabled = ptr.To(true)
			cfg.Metrics.IdleCPUThreshold = 25
			cfg.Metrics.IdleGPUThreshold = 5
			cfg.Server.DevPodReaperInterval = 30 * time.Second
			client := fake.NewSimpleClientset()
			m := New(client, nil, cfg)
			ctx := t.Context()
			ns := "u-alice"
			created, err := m.DevPods.CreateDevPod(groupContext(ctx), ns, api.CreateDevPodRequest{
				Name: "studio", Flavor: "cpu-small", Image: "pytorch-cpu", IdleTimeoutMinutes: 1,
			}, "")
			if err != nil {
				t.Fatal(err)
			}
			deployments := client.AppsV1().Deployments(ns)
			d, err := deployments.Get(ctx, created.Name, meta.GetOptions{})
			if err != nil {
				t.Fatal(err)
			}
			lastActivity := now.Add(-time.Hour)
			d.Annotations[lastActive] = lastActivity.Format(time.RFC3339Nano)
			if tt.gpu {
				d.Spec.Template.Spec.Containers[0].Resources.Requests["nvidia.com/gpu"] = resource.MustParse("1")
			}
			if d, err = deployments.Update(ctx, d, meta.UpdateOptions{}); err != nil {
				t.Fatal(err)
			}
			rs, err := client.AppsV1().ReplicaSets(ns).Create(ctx, &apps.ReplicaSet{ObjectMeta: meta.ObjectMeta{
				Name: "studio-rs", Labels: d.Labels, UID: "rs-studio", OwnerReferences: []meta.OwnerReference{*meta.NewControllerRef(d, apps.SchemeGroupVersion.WithKind("Deployment"))},
			}}, meta.CreateOptions{})
			if err != nil {
				t.Fatal(err)
			}
			_, err = client.CoreV1().Pods(ns).Create(ctx, &core.Pod{ObjectMeta: meta.ObjectMeta{
				Name: "studio-pod", Labels: d.Labels, UID: "pod-studio", OwnerReferences: []meta.OwnerReference{*meta.NewControllerRef(rs, apps.SchemeGroupVersion.WithKind("ReplicaSet"))},
			}, Spec: d.Spec.Template.Spec, Status: core.PodStatus{Phase: core.PodRunning}}, meta.CreateOptions{})
			if err != nil {
				t.Fatal(err)
			}
			for tick, value := range tt.samples {
				m = New(client, nil, cfg)
				sample, sampleTime = value, now.Add(time.Duration(tick)*cfg.Server.DevPodReaperInterval)
				if err := m.DevPods.ReapIdleDevPods(ctx, sampleTime); err != nil {
					t.Fatal(err)
				}
				current, err := deployments.Get(ctx, created.Name, meta.GetOptions{})
				if err != nil {
					t.Fatal(err)
				}
				shouldStop := tt.wantIdle && tick == len(tt.samples)-1
				if stopped := *current.Spec.Replicas == 0; stopped != shouldStop {
					t.Fatalf("tick %d (%s): replicas = %d, expected stopped = %t", tick, value, *current.Spec.Replicas, shouldStop)
				}
				if shouldStop && current.Annotations["next-hephaestus.io/stop-reason"] != "idle" {
					t.Fatalf("idle stop annotations = %v", current.Annotations)
				}
				if tt.wantTouch && current.Annotations[lastActive] != sampleTime.Format(time.RFC3339Nano) {
					t.Fatalf("active DevPod activity = %v", current.Annotations[lastActive])
				}
			}
		})
	}
}
