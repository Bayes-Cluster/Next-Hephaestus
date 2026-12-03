package k8s

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"strings"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/store"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	"github.com/google/uuid"
	apps "k8s.io/api/apps/v1"
	batch "k8s.io/api/batch/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/tools/cache"
	"k8s.io/client-go/util/workqueue"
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
	case api.DevPodIdleDelete:
		event.Kind, event.Severity, event.Title = "devpod.idle_deleted", "warning", "Idle DevPod deleted"
		event.Message = "The DevPod was deleted after exceeding its idle timeout. Its workspace is retained; recreate it to continue."
	case stopRuntime:
		event.Kind, event.Severity, event.Title = "devpod.max_runtime_stopped", "warning", "DevPod reached its maximum runtime"
		event.Message = "The DevPod was stopped after reaching max_runtime_minutes."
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

type terminalEvent struct {
	namespace                                          string
	key                                                string
	kind, resourceKind, name, severity, title, message string
}

func terminalObservation(obj meta.Object, kind, status string) (terminalEvent, bool) {
	if obj.GetUID() == "" || obj.GetLabels()[flavorLabel] == "" {
		return terminalEvent{}, false
	}
	event := api.PlatformEvent{ResourceKind: kind, ResourceName: obj.GetName()}
	switch {
	case kind == api.KindWorkflow && (status == "Failed" || status == "Error"):
		event.Kind, event.Severity, event.Title = "workflow.failed", "error", "Workflow failed"
	case kind == api.KindWorkflow && status == "Succeeded":
		event.Kind, event.Severity, event.Title = "workflow.succeeded", "info", "Workflow succeeded"
	case kind != api.KindWorkflow && status == "Failed":
		event.Kind, event.Severity, event.Title = "job.failed", "error", "Job failed"
	case kind != api.KindWorkflow && status == "Succeeded":
		event.Kind, event.Severity, event.Title = "job.succeeded", "info", "Job succeeded"
	default:
		return terminalEvent{}, false
	}
	event.Message = obj.GetName() + " reached " + status + "."
	return terminalEvent{obj.GetNamespace(), "terminal:" + kind + ":" + string(obj.GetUID()),
		event.Kind, event.ResourceKind, event.ResourceName, event.Severity, event.Title, event.Message}, true
}

func (m *Observer) RunPlatformEvents(ctx context.Context) {
	queue := workqueue.NewTypedRateLimitingQueue(workqueue.DefaultTypedControllerRateLimiter[terminalEvent]())
	defer queue.ShutDown()
	var removeHandlers []func()
	defer func() {
		for _, remove := range removeHandlers {
			remove()
		}
	}()
	addHandler := func(informer cache.SharedIndexInformer, observe func(any) (terminalEvent, bool)) {
		registration, err := informer.AddEventHandler(cache.ResourceEventHandlerFuncs{
			AddFunc: func(obj any) {
				if event, ok := observe(obj); ok {
					queue.Add(event)
				}
			},
			UpdateFunc: func(old, current any) {
				before, _ := observe(old)
				if event, ok := observe(current); ok && before != event {
					queue.Add(event)
				}
			},
		})
		if err != nil {
			slog.Error("register terminal event handler", "error", err)
			return
		}
		removeHandlers = append(removeHandlers, func() {
			if err := informer.RemoveEventHandler(registration); err != nil {
				slog.Error("remove terminal event handler", "error", err)
			}
		})
	}
	c := m.workloadCache
	addHandler(c.jobs, func(obj any) (terminalEvent, bool) {
		j := obj.(*batch.Job)
		if _, queued := j.Labels[queueLabel]; !queued || jobSetChild(j) {
			return terminalEvent{}, false
		}
		w := describeJob(j)
		return terminalObservation(w.object, w.kind, w.status)
	})
	if sets := c.resources[JobSets]; sets != nil {
		addHandler(sets, func(obj any) (terminalEvent, bool) {
			set := obj.(*unstructured.Unstructured)
			if _, queued := set.GetLabels()[queueLabel]; !queued {
				return terminalEvent{}, false
			}
			w := describeJobSet(set)
			return terminalObservation(w.object, w.kind, w.status)
		})
	}
	if workflows := c.resources[Workflows]; workflows != nil {
		addHandler(workflows, func(obj any) (terminalEvent, bool) {
			w := obj.(*unstructured.Unstructured)
			if w.GetLabels()[managedLabel] != managedValue {
				return terminalEvent{}, false
			}
			phase, _, _ := unstructured.NestedString(w.Object, "status", "phase")
			return terminalObservation(w, api.KindWorkflow, phase)
		})
	}
	stop := context.AfterFunc(ctx, queue.ShutDown)
	defer stop()
	for ctx.Err() == nil {
		event, shutdown := queue.Get()
		if shutdown {
			return
		}
		eventCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		err := m.recordTerminalEvent(eventCtx, event)
		cancel()
		if err != nil && ctx.Err() == nil {
			slog.Error("record terminal workload event", "error", err)
			queue.AddRateLimited(event)
		} else {
			queue.Forget(event)
		}
		queue.Done(event)
	}
}

func (m *Observer) recordTerminalEvent(ctx context.Context, event terminalEvent) error {
	tenant, err := m.dataStore.TenantByNamespace(ctx, event.namespace)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return m.dataStore.RecordEvent(ctx, tenant.ID, event.key, api.PlatformEvent{
		Kind: event.kind, ResourceKind: event.resourceKind, ResourceName: event.name,
		Severity: event.severity, Title: event.title, Message: event.message,
	})
}
