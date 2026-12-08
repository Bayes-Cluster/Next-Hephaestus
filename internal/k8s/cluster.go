package k8s

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/tenant"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	"github.com/prometheus/common/expfmt"
	"golang.org/x/sync/errgroup"
	core "k8s.io/api/core/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

type Cluster struct {
	Nodes  []ClusterNode  `json:"nodes"`
	Queues []ClusterQueue `json:"queues"`
	HAMi   HAMi           `json:"hami"`
}

type ClusterNode struct {
	Name              string       `json:"name"`
	Ready             bool         `json:"ready"`
	Roles             []string     `json:"roles"`
	Taints            []core.Taint `json:"taints"`
	CPUCapacity       string       `json:"cpu_capacity"`
	CPUAllocatable    string       `json:"cpu_allocatable"`
	MemoryCapacity    string       `json:"memory_capacity"`
	MemoryAllocatable string       `json:"memory_allocatable"`
	GPUCapacity       string       `json:"gpu_capacity"`
	GPUAllocatable    string       `json:"gpu_allocatable"`
}

type ClusterQueue struct {
	Name         string                       `json:"name"`
	Cohort       string                       `json:"cohort"`
	Pending      int64                        `json:"pending_workloads"`
	Admitted     int64                        `json:"admitted_workloads"`
	NominalQuota map[string]map[string]string `json:"nominal_quota"`
	Usage        map[string]map[string]string `json:"usage"`
}

type HAMi struct {
	Enabled bool         `json:"enabled"`
	GPUs    []ClusterGPU `json:"gpus"`
}

type ClusterGPU struct {
	Node             string  `json:"node"`
	DeviceUUID       string  `json:"device_uuid"`
	Model            string  `json:"model"`
	MemoryAllocated  int64   `json:"memory_allocated_bytes"`
	MemoryUsed       int64   `json:"memory_used_bytes"`
	MemoryTotal      int64   `json:"memory_total_bytes"`
	CoreAllocated    float64 `json:"core_allocated_ratio"`
	CoreUtilization  float64 `json:"core_utilization_ratio"`
	SharedContainers int64   `json:"shared_containers"`
}

func (m *Observer) Cluster(ctx context.Context) (Cluster, error) {
	out := Cluster{Nodes: []ClusterNode{}, Queues: []ClusterQueue{}}
	// The node, queue and HAMi reads are independent: run them concurrently and judge the
	// results once every source answered.
	group, gathered := errgroup.WithContext(ctx)
	var nodes *core.NodeList
	var queues []unstructured.Unstructured
	group.Go(func() error {
		list, err := m.client.CoreV1().Nodes().List(gathered, meta.ListOptions{})
		nodes = list
		return err
	})
	group.Go(func() error {
		list, err := m.clusterQueues(gathered)
		queues = list
		return err
	})
	group.Go(func() error {
		out.HAMi = readHAMi(gathered, m.cfg.Web.HAMiSchedulerMetricsURL, m.cfg.Web.HAMiDeviceMetricsURL)
		return nil
	})
	if err := group.Wait(); err != nil {
		return out, err
	}
	for _, n := range nodes.Items {
		cap, alloc := n.Status.Capacity, n.Status.Allocatable
		gpuCap, gpuAlloc := cap["nvidia.com/gpu"], alloc["nvidia.com/gpu"]
		node := ClusterNode{Name: n.Name, Roles: []string{}, Taints: append([]core.Taint{}, n.Spec.Taints...),
			CPUCapacity: cap.Cpu().String(), CPUAllocatable: alloc.Cpu().String(), MemoryCapacity: cap.Memory().String(),
			MemoryAllocatable: alloc.Memory().String(), GPUCapacity: gpuCap.String(), GPUAllocatable: gpuAlloc.String()}
		for _, c := range n.Status.Conditions {
			if c.Type == core.NodeReady {
				node.Ready = c.Status == core.ConditionTrue
			}
		}
		for key := range n.Labels {
			if role, ok := strings.CutPrefix(key, "node-role.kubernetes.io/"); ok {
				node.Roles = append(node.Roles, role)
			}
		}
		sort.Strings(node.Roles)
		out.Nodes = append(out.Nodes, node)
	}
	for i := range queues {
		q := &queues[i]
		pending, _, _ := unstructured.NestedInt64(q.Object, "status", "pendingWorkloads")
		admitted, _, _ := unstructured.NestedInt64(q.Object, "status", "admittedWorkloads")
		groups, _, _ := unstructured.NestedSlice(q.Object, "spec", "resourceGroups")
		quota := map[string]map[string]string{}
		for _, group := range groups {
			if g, ok := group.(map[string]any); ok {
				collectResources(quota, g, "flavors", "nominalQuota")
			}
		}
		usage := map[string]map[string]string{}
		collectResources(usage, q.Object, "status.flavorsUsage", "total")
		out.Queues = append(out.Queues, ClusterQueue{Name: q.GetName(), Cohort: tenant.Cohort(q), Pending: pending, Admitted: admitted, NominalQuota: quota, Usage: usage})
	}
	return out, nil
}

// clusterQueues lists the Kueue ClusterQueues of the cluster.
func (m *Observer) clusterQueues(ctx context.Context) ([]unstructured.Unstructured, error) {
	list, err := m.dynamic.Resource(tenant.KueueResource(m.cfg.Tenant.KueueAPIVersion, "clusterqueues")).List(ctx, meta.ListOptions{})
	if err != nil {
		return nil, err
	}
	return list.Items, nil
}

// ClusterQueues lists every Kueue ClusterQueue with its cohort, ordered by name.
func (m *Observer) ClusterQueues(ctx context.Context) ([]api.ClusterQueueOption, error) {
	queues, err := m.clusterQueues(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]api.ClusterQueueOption, 0, len(queues))
	for i := range queues {
		out = append(out, api.ClusterQueueOption{Name: queues[i].GetName(), Cohort: tenant.Cohort(&queues[i])})
	}
	slices.SortFunc(out, func(a, b api.ClusterQueueOption) int { return strings.Compare(a.Name, b.Name) })
	return out, nil
}

func collectResources(out map[string]map[string]string, obj map[string]any, path, key string) {
	flavors, _, _ := unstructured.NestedSlice(obj, strings.Split(path, ".")...)
	forEachFlavor(flavors, func(name string, resources []any) {
		out[name] = map[string]string{}
		for _, value := range resources {
			r, ok := value.(map[string]any)
			if !ok {
				continue
			}
			resource, _, _ := unstructured.NestedString(r, "name")
			if quantity, ok := r[key]; ok {
				out[name][resource] = fmt.Sprint(quantity)
			}
		}
	})
}

func readHAMi(ctx context.Context, scheduler, device string) HAMi {
	out := HAMi{Enabled: scheduler != "" || device != "", GPUs: []ClusterGPU{}}
	gpus := map[string]*ClusterGPU{}
	for _, endpoint := range []string{scheduler, device} {
		if endpoint == "" {
			continue
		}
		if err := scrapeHAMi(ctx, endpoint, gpus); err != nil {
			slog.Warn("HAMi metrics unavailable", "error", err)
		}
	}
	for _, gpu := range gpus {
		out.GPUs = append(out.GPUs, *gpu)
	}
	sort.Slice(out.GPUs, func(i, j int) bool { return out.GPUs[i].DeviceUUID < out.GPUs[j].DeviceUUID })
	return out
}

var hamiMetricsClient = &http.Client{Timeout: 3 * time.Second}

func scrapeHAMi(ctx context.Context, endpoint string, gpus map[string]*ClusterGPU) error {
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return err
	}
	resp, err := hamiMetricsClient.Do(r)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("metrics returned HTTP %d", resp.StatusCode)
	}
	var parser expfmt.TextParser
	families, err := parser.TextToMetricFamilies(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return err
	}
	for name, family := range families {
		var update func(*ClusterGPU, float64)
		switch name {
		case "GPUDeviceMemoryLimit", "hami_gpu_memory_limit_bytes":
			update = func(g *ClusterGPU, v float64) { g.MemoryTotal = int64(v) }
		case "GPUDeviceMemoryAllocated", "hami_gpu_memory_allocated_bytes":
			update = func(g *ClusterGPU, v float64) { g.MemoryAllocated = int64(v) }
		case "hami_host_gpu_memory_used_bytes", "Device_memory_used":
			update = func(g *ClusterGPU, v float64) { g.MemoryUsed = int64(v) }
		case "GPUDeviceCoreAllocated", "hami_gpu_core_allocated_ratio":
			update = func(g *ClusterGPU, v float64) { g.CoreAllocated = v / 100 }
		case "hami_host_gpu_utilization_ratio", "Device_utilization":
			update = func(g *ClusterGPU, v float64) { g.CoreUtilization = v / 100 }
		case "GPUDeviceSharedNum", "hami_gpu_shared_count":
			update = func(g *ClusterGPU, v float64) { g.SharedContainers = int64(v) }
		default:
			continue
		}
		for _, metric := range family.Metric {
			tags := map[string]string{}
			for _, l := range metric.Label {
				tags[l.GetName()] = l.GetValue()
			}
			id := firstMetricLabel(tags, "device_uuid", "deviceuuid")
			value := metric.GetGauge().GetValue()
			if metric.Untyped != nil {
				value = metric.GetUntyped().GetValue()
			}
			if id == "" || math.IsNaN(value) || math.IsInf(value, 0) || value < 0 || value >= math.MaxInt64 {
				continue
			}
			g := gpus[id]
			if g == nil {
				g = &ClusterGPU{DeviceUUID: id}
				gpus[id] = g
			}
			if node := firstMetricLabel(tags, "node", "nodeid", "nodename"); node != "" {
				g.Node = node
			}
			if name := firstMetricLabel(tags, "device_type", "devicetype", "deviceproductname"); name != "" {
				g.Model = name
			}
			update(g, value)
		}
	}
	return nil
}

func firstMetricLabel(tags map[string]string, names ...string) string {
	for _, name := range names {
		if tags[name] != "" {
			return tags[name]
		}
	}
	return ""
}
