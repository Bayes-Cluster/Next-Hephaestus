package k8s

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/billing"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	core "k8s.io/api/core/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/util/retry"
	"k8s.io/utils/ptr"
)

const meterNameLabel = "next-hephaestus.io/workload"

func (m *Manager) BillingSamples(ctx context.Context) ([]billing.Sample, error) {
	pods, err := m.client.CoreV1().Pods("").List(ctx, meta.ListOptions{FieldSelector: "status.phase=Running"})
	if err != nil {
		return nil, err
	}
	cards := map[string]int64{}
	for _, f := range m.cfg.Flavors {
		cards[f.Name] = f.CardMemoryMiB
	}
	out := []billing.Sample{}
	for _, p := range pods.Items {
		if p.Status.Phase != core.PodRunning || !strings.HasPrefix(p.Namespace, "u-") || p.UID == "" {
			continue
		}
		kind, name, flavor := p.Labels[kindLabel], p.Labels[meterNameLabel], p.Labels[flavorLabel]
		if p.Labels[managedLabel] != managedValue {
			kind, name, flavor = m.legacyBatchPod(ctx, &p)
		}
		if kind == api.KindDevPod && name == "" {
			name = p.Labels[devPodLabel]
			if d, lookupErr := m.devDeployment(ctx, p.Namespace, name); lookupErr == nil {
				flavor = d.Labels[flavorLabel]
			}
		}
		if kind == "" && p.Labels["workflows.argoproj.io/workflow"] != "" {
			kind, name = api.KindWorkflow, p.Labels["workflows.argoproj.io/workflow"]
			if w, lookupErr := m.workflow(ctx, p.Namespace, name); lookupErr == nil {
				flavor = w.GetLabels()[flavorLabel]
			}
		}
		if name == "" || kind == "" {
			continue
		}
		card := cards[flavor]
		if card == 0 {
			card = m.cfg.Billing.CardMemoryMiB
		}
		b := api.UsageBucket{WorkloadUID: string(p.UID), WorkloadKind: kind, WorkloadName: name, Flavor: flavor}
		var valid = true
		for _, c := range p.Spec.Containers {
			r := c.Resources.Requests
			cpu, memory, storage := r.Cpu(), r.Memory(), r.StorageEphemeral()
			b.CPUMillis += cpu.MilliValue()
			b.MemoryMiB += (memory.Value() + 1048575) / 1048576
			b.StorageGiB += float64(storage.Value()) / (1 << 30)
			gpu, mem, cores := r["nvidia.com/gpu"], r["nvidia.com/gpumem"], r["nvidia.com/gpucores"]
			share, shareErr := billing.FractionalGPU(gpu.Value(), mem.Value(), cores.Value(), card)
			if shareErr != nil {
				err = errors.Join(err, fmt.Errorf("%s/%s: %w", p.Namespace, p.Name, shareErr))
				valid = false
				break
			}
			b.VGPUFraction += share
			for name, q := range r {
				if strings.HasPrefix(string(name), "nvidia.com/mig-") {
					b.VGPUFraction += float64(q.Value())
				}
			}
		}
		if valid {
			out = append(out, billing.Sample{Namespace: p.Namespace, Bucket: b})
		}
	}
	return out, err
}

func (m *Manager) legacyBatchPod(ctx context.Context, p *core.Pod) (kind, name, flavor string) {
	owner := meta.GetControllerOf(p)
	if owner == nil {
		return "", "", ""
	}
	var workload meta.Object
	var err error
	switch {
	case owner.Kind == "Job" && owner.APIVersion == "batch/v1":
		kind = api.KindJob
		workload, err = m.client.BatchV1().Jobs(p.Namespace).Get(ctx, owner.Name, meta.GetOptions{})
	case owner.Kind == "PyTorchJob" && owner.APIVersion == "kubeflow.org/v1":
		kind = api.KindPyTorch
		workload, err = m.dynamic.Resource(PyTorchJobs).Namespace(p.Namespace).Get(ctx, owner.Name, meta.GetOptions{})
	default:
		return "", "", ""
	}
	if err != nil || workload.GetUID() != owner.UID {
		return "", "", ""
	}
	labels := workload.GetLabels()
	if labels[flavorLabel] == "" || labels[queueLabel] == "" {
		return "", "", ""
	}
	return kind, owner.Name, labels[flavorLabel]
}

func (m *Manager) SuspendDevPods(ctx context.Context, ns string) error {
	client := m.client.AppsV1().Deployments(ns)
	list, err := client.List(ctx, meta.ListOptions{LabelSelector: devSelector.String()})
	if err != nil {
		return err
	}
	for _, d := range list.Items {
		err = errors.Join(err, retry.RetryOnConflict(retry.DefaultRetry, func() error {
			current, e := m.devDeployment(ctx, ns, d.Name)
			if e != nil {
				return e
			}
			if ptr.Deref(current.Spec.Replicas, 1) == 0 {
				return nil
			}
			current.Spec.Replicas = ptr.To(int32(0))
			_, e = client.Update(ctx, current, meta.UpdateOptions{})
			return e
		}))
	}
	return err
}
