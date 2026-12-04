package k8s

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/billing"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/store"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	apps "k8s.io/api/apps/v1"
	batch "k8s.io/api/batch/v1"
	core "k8s.io/api/core/v1"
	apie "k8s.io/apimachinery/pkg/api/errors"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const (
	meterNameLabel       = "next-hephaestus.io/workload"
	cardMemoryAnnotation = "next-hephaestus.io/card-memory-mib"
)

func rateAnnotations(version int64, f api.FlavorInfo, defaultCardMemory int64) map[string]string {
	if version == 0 {
		return nil
	}
	cardMemory := f.CardMemoryMiB
	if cardMemory == 0 {
		cardMemory = defaultCardMemory
	}
	return map[string]string{api.RateVersionAnnotation: strconv.FormatInt(version, 10), cardMemoryAnnotation: strconv.FormatInt(cardMemory, 10)}
}

func (m *Observer) BillingSamples(ctx context.Context) ([]billing.Sample, error) {
	if m.workloadCache != nil && !m.workloadCache.jobs.HasSynced() {
		return nil, apie.NewServiceUnavailable("job cache is synchronizing")
	}
	pods, err := m.listPods(ctx, "", meta.ListOptions{FieldSelector: "status.phase=Running"})
	if err != nil {
		return nil, err
	}
	cards := map[string]int64{}
	for _, f := range m.cfg.Flavors {
		cards[f.Name] = f.CardMemoryMiB
	}
	if m.dataStore != nil {
		catalog, catalogErr := store.ResolveCatalog(ctx, m.dataStore, m.cfg)
		if catalogErr != nil {
			return nil, catalogErr
		}
		for _, f := range catalog.Flavors {
			cards[f.Name] = f.CardMemoryMiB
		}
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
			if d, lookupErr := m.devPods.devDeployment(ctx, p.Namespace, name); lookupErr == nil {
				flavor = d.Labels[flavorLabel]
			}
		}
		if kind == "" && p.Labels["workflows.argoproj.io/workflow"] != "" {
			kind, name = api.KindWorkflow, p.Labels["workflows.argoproj.io/workflow"]
			if w, lookupErr := m.workflowService.workflow(ctx, p.Namespace, name); lookupErr == nil {
				flavor = w.GetLabels()[flavorLabel]
			}
		}
		if name == "" || kind == "" {
			continue
		}
		group := p.Labels[groupLabel]
		if group == "" && m.dataStore != nil {
			_, assigned, lookupErr := m.dataStore.LegacyWorkloadGroup(ctx, p.Namespace)
			if lookupErr != nil {
				err = errors.Join(err, fmt.Errorf("resolve legacy Pod %s/%s billing group: %w", p.Namespace, p.Name, lookupErr))
				continue
			}
			group = assigned
		}
		if group == "" {
			continue
		}
		card := cards[flavor]
		if card == 0 {
			card = m.cfg.Billing.CardMemoryMiB
		}
		if pinned, parseErr := strconv.ParseInt(p.Annotations[cardMemoryAnnotation], 10, 64); parseErr == nil {
			card = pinned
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
			out = append(out, billing.Sample{Namespace: p.Namespace, GroupID: group, Bucket: b, RateVersion: p.Annotations[api.RateVersionAnnotation]})
		}
	}
	return out, err
}

func (m *Observer) legacyBatchPod(ctx context.Context, p *core.Pod) (kind, name, flavor string) {
	owner := meta.GetControllerOf(p)
	if owner == nil || owner.Kind != "Job" || owner.APIVersion != "batch/v1" {
		return "", "", ""
	}
	var job *batch.Job
	var err error
	if m.workloadCache == nil || !m.workloadCache.jobs.HasSynced() {
		job, err = m.client.BatchV1().Jobs(p.Namespace).Get(ctx, owner.Name, meta.GetOptions{})
	} else {
		job, err = cachedGet[*batch.Job](m.workloadCache.jobs, p.Namespace, owner.Name, batch.Resource("jobs"))
	}
	if err != nil || job.UID != owner.UID || jobSetChild(job) {
		return "", "", ""
	}
	labels := job.Labels
	if labels[flavorLabel] == "" || labels[queueLabel] == "" {
		return "", "", ""
	}
	return api.KindJob, owner.Name, labels[flavorLabel]
}

// ReconcileDevPodBilling puts DevPods of suspended groups on billing hold and turns the hold
// of a recovered group into a manual stop.
func (m *Observer) ReconcileDevPodBilling(ctx context.Context, db *store.Store, suspended []string) error {
	list, err := m.client.AppsV1().Deployments(meta.NamespaceAll).List(ctx, meta.ListOptions{LabelSelector: devSelector.String()})
	if err != nil {
		return err
	}
	for i := range list.Items {
		d := &list.Items[i]
		if d.DeletionTimestamp != nil {
			continue
		}
		group := d.Labels[groupLabel]
		if group == "" {
			_, assigned, lookupErr := db.LegacyWorkloadGroup(ctx, d.Namespace)
			if lookupErr != nil {
				err = errors.Join(err, fmt.Errorf("resolve legacy DevPod %s/%s billing group: %w", d.Namespace, d.Name, lookupErr))
				continue
			}
			group = assigned
		}
		held := slices.Contains(suspended, group)
		if !held && devStopReason(d) != stopBilling {
			continue
		}
		current, changeErr := m.devPods.changeDevPod(ctx, d, func(current *apps.Deployment) (bool, error) {
			currentGroup := current.Labels[groupLabel]
			if currentGroup == "" {
				currentGroup = group
			}
			g, e := db.GroupByID(ctx, currentGroup)
			if e != nil {
				return false, e
			}
			if g.BillingState != "suspended" {
				if g.BalanceMicros >= 0 && devStopReason(current) == stopBilling {
					setDevStopReason(current, stopManual)
					return true, nil
				}
				return false, nil
			}
			if devStopReason(current) == stopBilling && current.Spec.Replicas != nil && *current.Spec.Replicas == 0 {
				return false, nil
			}
			if err := m.recordDevPodStop(ctx, db, current); err != nil {
				return false, err
			}
			m.devPods.bindStoppingPod(ctx, current)
			markDevPodStop(current, stopBilling)
			return true, nil
		})
		if changeErr == nil {
			_, changeErr = m.flushDevPodStop(ctx, db, current)
		}
		if !apie.IsNotFound(changeErr) {
			err = errors.Join(err, changeErr)
		}
	}
	return err
}
