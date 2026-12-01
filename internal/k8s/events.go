package k8s

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/store"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	"github.com/google/uuid"
	apps "k8s.io/api/apps/v1"
	apie "k8s.io/apimachinery/pkg/api/errors"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/dynamic"
)

const devPodEventAnnotation = "next-hephaestus.io/pending-stop-event"

func markDevPodStop(d *apps.Deployment, reason string) {
	setDevStopReason(d, reason)
	d.Annotations[devPodEventAnnotation] = reason + ":" + uuid.NewString()
}

func (m *Observer) recordDevPodStop(ctx context.Context, db *store.Store, d *apps.Deployment) error {
	marker := d.Annotations[devPodEventAnnotation]
	if db == nil || marker == "" || d.UID == "" {
		return nil
	}
	reason, _, _ := strings.Cut(marker, ":")
	event := api.PlatformEvent{ResourceKind: api.KindDevPod, ResourceName: d.Name}
	switch reason {
	case stopIdle:
		event.Kind, event.Severity, event.Title = "devpod.idle_stopped", "info", "Idle DevPod stopped"
		event.Message = "The DevPod was stopped after exceeding its idle timeout."
	case stopBilling:
		event.Kind, event.Severity, event.Title = "devpod.billing_hold", "warning", "DevPod on billing hold"
		event.Message = "The DevPod was stopped because the tenant's billing state is suspended."
	default:
		return nil
	}
	t, err := db.TenantByNamespace(ctx, d.Namespace)
	if err != nil {
		return err
	}
	return db.RecordEvent(ctx, t.ID, "devpod:"+string(d.UID)+":"+marker, event)
}

func (m *Observer) flushDevPodStop(ctx context.Context, db *store.Store, d *apps.Deployment) (*apps.Deployment, error) {
	if db == nil || d.Annotations[devPodEventAnnotation] == "" {
		return d, nil
	}
	if err := m.recordDevPodStop(ctx, db, d); err != nil {
		return nil, err
	}
	cleared := d.DeepCopy()
	delete(cleared.Annotations, devPodEventAnnotation)
	return m.client.AppsV1().Deployments(d.Namespace).Update(ctx, cleared, meta.UpdateOptions{})
}

func (m *Observer) scanTerminalEvents(ctx context.Context) error {
	tenants, err := m.dataStore.Tenants(ctx)
	if err != nil {
		return err
	}
	byNamespace := make(map[string]string, len(tenants))
	for _, t := range tenants {
		byNamespace[t.Namespace] = t.ID
	}
	record := func(obj meta.Object, kind, status string) {
		id := byNamespace[obj.GetNamespace()]
		if id == "" || obj.GetUID() == "" || obj.GetLabels()[flavorLabel] == "" {
			return
		}
		event := api.PlatformEvent{ResourceKind: kind, ResourceName: obj.GetName()}
		switch {
		case kind == api.KindWorkflow && (status == "Failed" || status == "Error"):
			event.Kind, event.Severity, event.Title = "workflow.failed", "error", "Workflow failed"
		case kind != api.KindWorkflow && status == "Failed":
			event.Kind, event.Severity, event.Title = "job.failed", "error", "Job failed"
		case kind != api.KindWorkflow && status == "Succeeded":
			event.Kind, event.Severity, event.Title = "job.succeeded", "info", "Job succeeded"
		default:
			return
		}
		event.Message = obj.GetName() + " reached " + status + "."
		err = errors.Join(err, m.dataStore.RecordEvent(ctx, id, "terminal:"+kind+":"+string(obj.GetUID()), event))
	}
	// Queue and flavor labels also identify jobs admitted before T22.
	jobOptions := meta.ListOptions{LabelSelector: queueLabel + "," + flavorLabel}
	jobs, listErr := m.client.BatchV1().Jobs(meta.NamespaceAll).List(ctx, jobOptions)
	if listErr != nil {
		err = errors.Join(err, listErr)
	} else {
		for i := range jobs.Items {
			if jobSetChild(&jobs.Items[i]) {
				continue
			}
			w := describeJob(&jobs.Items[i])
			record(w.object, w.kind, w.status)
		}
	}
	if m.dynamic == nil {
		return err
	}
	scan := func(resource dynamic.NamespaceableResourceInterface, options meta.ListOptions, observe func(*unstructured.Unstructured)) {
		list, listErr := resource.List(ctx, options)
		if listErr != nil {
			if !apie.IsNotFound(listErr) {
				err = errors.Join(err, listErr)
			}
			return
		}
		for i := range list.Items {
			observe(&list.Items[i])
		}
	}
	scan(m.dynamic.Resource(JobSets), jobOptions, func(obj *unstructured.Unstructured) {
		w := describeJobSet(obj)
		record(w.object, w.kind, w.status)
	})
	scan(m.dynamic.Resource(Workflows), meta.ListOptions{LabelSelector: managedLabel + "=" + managedValue}, func(obj *unstructured.Unstructured) {
		phase, _, _ := unstructured.NestedString(obj.Object, "status", "phase")
		record(obj, api.KindWorkflow, phase)
	})
	return err
}

func (m *Observer) RunPlatformEvents(ctx context.Context) {
	ticker := time.NewTicker(10 * time.Second)
	defer ticker.Stop()
	for ctx.Err() == nil {
		scanCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		err := m.scanTerminalEvents(scanCtx)
		cancel()
		if err != nil && ctx.Err() == nil {
			slog.Error("scan terminal workload events", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
