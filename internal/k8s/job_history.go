package k8s

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/store"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	apps "k8s.io/api/apps/v1"
	batch "k8s.io/api/batch/v1"
	core "k8s.io/api/core/v1"
	apie "k8s.io/apimachinery/pkg/api/errors"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/cache"
	"k8s.io/client-go/util/workqueue"
)

const historyFinalizer = "next-hephaestus.io/job-history"
const historyOwnerKey = "next-hephaestus.io/history-owner"
const historyPodWait = 2 * time.Minute

var errWaitingForPodExit = errors.New("waiting for deleting Pod to report termination")

func (m *dependencies) acknowledgeHistory(ctx context.Context, obj meta.Object) error {
	if obj.GetDeletionTimestamp() == nil || !slices.Contains(obj.GetFinalizers(), historyFinalizer) {
		return nil
	}
	finalizers := slices.DeleteFunc(slices.Clone(obj.GetFinalizers()), func(s string) bool { return s == historyFinalizer })
	return m.patchHistoryFinalizers(ctx, obj, finalizers)
}

func (m *dependencies) patchHistoryFinalizers(ctx context.Context, obj meta.Object, finalizers []string) error {
	patch, err := json.Marshal(map[string]any{"metadata": map[string]any{
		"uid": obj.GetUID(), "resourceVersion": obj.GetResourceVersion(), "finalizers": finalizers,
	}})
	if err != nil {
		return err
	}
	ns, name := obj.GetNamespace(), obj.GetName()
	switch item := obj.(type) {
	case *core.Pod:
		_, err = m.client.CoreV1().Pods(ns).Patch(ctx, name, types.MergePatchType, patch, meta.PatchOptions{})
	case *batch.Job:
		_, err = m.client.BatchV1().Jobs(ns).Patch(ctx, name, types.MergePatchType, patch, meta.PatchOptions{})
	case *apps.Deployment:
		_, err = m.client.AppsV1().Deployments(ns).Patch(ctx, name, types.MergePatchType, patch, meta.PatchOptions{})
	case *apps.ReplicaSet:
		_, err = m.client.AppsV1().ReplicaSets(ns).Patch(ctx, name, types.MergePatchType, patch, meta.PatchOptions{})
	case *unstructured.Unstructured:
		resource := Workflows
		if item.GetKind() == jobSetKind {
			resource = JobSets
		}
		_, err = m.dynamic.Resource(resource).Namespace(ns).Patch(ctx, name, types.MergePatchType, patch, meta.PatchOptions{})
	}
	// A changed object is handled by the next informer observation.
	if apie.IsNotFound(err) || apie.IsConflict(err) || apie.IsInvalid(err) {
		return nil
	}
	return err
}

// historyWrite holds one pending history write under its object key.
type historyWrite struct {
	write func(context.Context) error
}

// historyQueue pairs the workqueue with the newest write per object key. Informer handlers
// observe the same object many times before the worker runs, and each observation used to
// enqueue its own closure pointer, which defeated the workqueue's by-equality dedup. Now the
// comparable key rides the queue and each key stages only its newest write.
type historyQueue struct {
	mu     sync.Mutex
	latest map[string]*historyWrite
	queue  workqueue.TypedRateLimitingInterface[string]
}

func newHistoryQueue() *historyQueue {
	return &historyQueue{
		latest: make(map[string]*historyWrite),
		queue:  workqueue.NewTypedRateLimitingQueue(workqueue.DefaultTypedControllerRateLimiter[string]()),
	}
}

// add stages write as the key's pending write and enqueues the key. A write staged while the
// key is mid-flight marks the workqueue entry dirty, so the worker runs it again after Done.
func (h *historyQueue) add(key string, write func(context.Context) error) {
	h.mu.Lock()
	h.latest[key] = &historyWrite{write: write}
	h.mu.Unlock()
	h.queue.Add(key)
}

// pop returns the oldest queued key with its staged write.
func (h *historyQueue) pop() (string, *historyWrite, bool) {
	key, stopped := h.queue.Get()
	if stopped {
		return "", nil, true
	}
	h.mu.Lock()
	write := h.latest[key]
	h.mu.Unlock()
	return key, write, false
}

// finish reports a popped write's outcome. A failed write keeps its staged closure (a newer
// observation may have replaced it) and requeues under the rate limiter. A successful write
// is removed only while it is still the newest for its key, so a write staged between pop and
// finish is never lost: the worker then runs it on the dirty re-queue.
func (h *historyQueue) finish(key string, write *historyWrite, err error) {
	if err != nil {
		slog.Error("record job history", "uid", key, "error", err)
		h.queue.AddRateLimited(key)
	} else {
		if write != nil {
			h.mu.Lock()
			if h.latest[key] == write {
				delete(h.latest, key)
			}
			h.mu.Unlock()
		}
		h.queue.Forget(key)
	}
	h.queue.Done(key)
}

func (m *Observer) ConfigureJobHistory(ctx context.Context, db *store.Store) error {
	m.historyStore = db
	go m.replayJobHistory(ctx)
	queue := newHistoryQueue()
	m.enqueueHistory = func(job api.JobRecord) {
		queue.add(job.UID, func(ctx context.Context) error { return m.persistJobHistory(ctx, job) })
	}
	go func() {
		<-ctx.Done()
		queue.queue.ShutDown()
	}()
	go func() {
		for {
			key, write, stopped := queue.pop()
			if stopped {
				return
			}
			if write == nil {
				// Unreachable while every add stages its closure before enqueueing.
				queue.finish(key, nil, nil)
				continue
			}
			attempt, cancel := context.WithTimeout(ctx, 20*time.Second)
			err := write.write(attempt)
			cancel()
			queue.finish(key, write, err)
		}
	}()
	c := m.workloadCache
	for _, informer := range []cache.SharedIndexInformer{c.pods, c.jobs, c.replicas} {
		observe := func(raw any, deleted bool) {
			if tombstone, ok := raw.(cache.DeletedFinalStateUnknown); ok {
				raw = tombstone.Obj
				deleted = true
			}
			obj, ok := raw.(meta.Object)
			if !ok || obj.GetUID() == "" {
				return
			}
			owner := meta.GetControllerOf(obj)
			if owner == nil || owner.UID == "" {
				return
			}
			ns, uid, parent := obj.GetNamespace(), string(obj.GetUID()), string(owner.UID)
			switch item := raw.(type) {
			case *core.Pod:
				if item.Labels[managedLabel] != managedValue {
					return
				}
				status := podStatus(*item)
				if key := item.Annotations[historyOwnerKey]; key != "" && item.Labels[kindLabel] == api.KindDevPod {
					parent = key
				}
				queue.add(uid, func(ctx context.Context) error {
					if owner.Kind == "Workflow" && obj.GetDeletionTimestamp() == nil && !slices.Contains(obj.GetFinalizers(), historyFinalizer) {
						if err := m.patchHistoryFinalizers(ctx, obj, append(slices.Clone(obj.GetFinalizers()), historyFinalizer)); err != nil {
							return err
						}
					}
					terminal := item.Status.Phase == core.PodSucceeded || item.Status.Phase == core.PodFailed
					if !deleted && (terminal || item.DeletionTimestamp != nil) {
						if stamp := item.DeletionTimestamp; stamp != nil && item.Spec.NodeName != "" && !terminal && time.Now().Before(stamp.Add(historyPodWait)) {
							return errWaitingForPodExit
						}
						if err := m.archiveJobPod(ctx, item, owner); err != nil {
							if item.DeletionTimestamp == nil || time.Now().Before(item.DeletionTimestamp.Add(historyPodWait)) {
								e := historyEvidence{Namespace: ns, UID: uid, Owner: parent, Pod: true, Created: item.CreationTimestamp.Time, Exit: status.ExitCode}
								return errors.Join(err, m.writeHistoryEvidence(ctx, e))
							}
							slog.Warn("Pod log archive deadline reached", "uid", uid, "error", err)
						}
					}
					if terminal && status.ExitCode != nil {
						return m.saveDeletingHistory(ctx, obj, historyEvidence{Namespace: ns, UID: uid, Owner: parent, Pod: true, Created: item.CreationTimestamp.Time, Exit: status.ExitCode}, deleted)
					} else if deleted || item.DeletionTimestamp != nil || item.Labels[kindLabel] == api.KindDevPod {
						if stamp := item.DeletionTimestamp; !deleted && stamp != nil && item.Spec.NodeName != "" && !terminal && time.Now().Before(stamp.Add(historyPodWait)) {
							return errWaitingForPodExit
						}
						return m.saveDeletingHistory(ctx, obj, historyEvidence{Namespace: ns, UID: uid, Owner: parent, Pod: true, Created: item.CreationTimestamp.Time}, deleted)
					}
					return m.acknowledgeHistory(ctx, obj)
				})
			case *batch.Job, *apps.ReplicaSet:
				if owner.Kind != jobSetKind && owner.Kind != "Deployment" {
					return
				}
				queue.add(uid, func(ctx context.Context) error {
					if rs, ok := item.(*apps.ReplicaSet); ok && rs.Spec.Template.Labels[kindLabel] == api.KindDevPod &&
						obj.GetDeletionTimestamp() == nil && !slices.Contains(obj.GetFinalizers(), historyFinalizer) {
						if err := m.patchHistoryFinalizers(ctx, obj, append(slices.Clone(obj.GetFinalizers()), historyFinalizer)); err != nil {
							return err
						}
					}
					e := historyEvidence{Namespace: ns, UID: uid, Owner: parent}
					if child, ok := item.(*batch.Job); ok && child.Status.StartTime != nil {
						e.Start = &child.Status.StartTime.Time
					}
					return m.saveDeletingHistory(ctx, obj, e, deleted)
				})
			}
		}
		if _, err := informer.AddEventHandler(cache.ResourceEventHandlerFuncs{
			AddFunc: func(obj any) { observe(obj, false) }, UpdateFunc: func(old, next any) {
				if old.(meta.Object).GetUID() != next.(meta.Object).GetUID() {
					observe(old, true)
				}
				observe(next, false)
			}, DeleteFunc: func(obj any) { observe(obj, true) },
		}); err != nil {
			return err
		}
	}
	for _, informer := range []cache.SharedIndexInformer{c.deployments, c.resources[JobSets], c.resources[Workflows]} {
		if informer == nil {
			continue
		}
		observe := func(obj any, deleted bool) {
			if tombstone, ok := obj.(cache.DeletedFinalStateUnknown); ok {
				obj = tombstone.Obj
			}
			if object, ok := obj.(meta.Object); ok {
				job, ok := jobRecord(object, deleted || object.GetDeletionTimestamp() != nil)
				if !ok {
					return
				}
				queue.add(job.UID, func(ctx context.Context) error {
					m.refineFailureReason(ctx, object, &job)
					return m.saveDeletingHistory(ctx, object, historyEvidence{Job: &job}, deleted)
				})
			}
		}
		if _, err := informer.AddEventHandler(cache.ResourceEventHandlerFuncs{
			AddFunc: func(obj any) { observe(obj, false) },
			UpdateFunc: func(old, next any) {
				if old.(meta.Object).GetUID() != next.(meta.Object).GetUID() {
					observe(old, true)
				}
				observe(next, false)
			},
			DeleteFunc: func(obj any) { observe(obj, true) },
		}); err != nil {
			return err
		}
	}
	return nil
}

func (m *dependencies) recordJob(ctx context.Context, object meta.Object, deleted bool) {
	if m.historyStore == nil {
		return
	}
	job, ok := jobRecord(object, deleted)
	if !ok {
		return
	}
	m.refineFailureReason(ctx, object, &job)
	job.InitialSnapshot = true
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if job.Terminal {
		job.ExitCode = m.historyExitCode(ctx, object, job)
	}
	if err := m.persistJobHistory(ctx, job); err != nil {
		m.enqueueHistory(job)
	}
}

func (m *dependencies) persistJobHistory(ctx context.Context, job api.JobRecord) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	tenant, err := m.historyStore.TenantByNamespace(ctx, job.Namespace)
	if err != nil {
		return err
	}
	job.TenantID = tenant.ID
	return m.historyStore.RecordJob(ctx, job)
}

// refineFailureReason surfaces the child Job's cause whenever no restart budget
// was configured: with maxRestarts 0 the JobSet reports its generic restart
// reason where a batch Job said BackoffLimitExceeded or DeadlineExceeded,
// whatever the replica count. When restarts were configured and exhausted, the
// JobSet reason is the cause and stays. A failure-policy rule that ended the
// set early is refined regardless of the budget: the deadline rule reports
// FailJobSetFailurePolicyAction where the child Job said DeadlineExceeded.
func (m *dependencies) refineFailureReason(ctx context.Context, object meta.Object, job *api.JobRecord) {
	if job.Kind != api.KindJob || job.Status != "Failed" {
		return
	}
	switch job.Reason {
	case "ReachedMaxRestarts", "FailedJobs", "DeadlineExceeded", "FailJobSetFailurePolicyAction":
	default:
		return
	}
	set, ok := object.(*unstructured.Unstructured)
	if !ok || set.GetKind() != jobSetKind {
		return
	}
	if maxRestarts, found, _ := unstructured.NestedInt64(set.Object, "spec", "failurePolicy", "maxRestarts"); found && maxRestarts > 0 && job.Reason != "FailJobSetFailurePolicyAction" {
		return
	}
	children, err := m.listJobs(ctx, set.GetNamespace(), meta.ListOptions{})
	if err != nil {
		return
	}
	find := func(children *batch.JobList) bool {
		for _, child := range children.Items {
			if !jobSetChild(&child) || !meta.IsControlledBy(&child, object) {
				continue
			}
			for _, c := range child.Status.Conditions {
				if c.Type == batch.JobFailed && c.Status == core.ConditionTrue {
					job.Reason = c.Reason
					return true
				}
			}
		}
		return false
	}
	if find(children) {
		return
	}
	// The informer cache can lag the child's JobFailed condition; one live
	// list closes that before the record settles on the JobSet reason.
	if m.workloadCache != nil && m.workloadCache.jobs.HasSynced() {
		if live, err := m.client.BatchV1().Jobs(set.GetNamespace()).List(ctx, meta.ListOptions{}); err == nil {
			find(live)
		}
	}
}

func (m *dependencies) historyExitCode(ctx context.Context, object meta.Object, job api.JobRecord) *int32 {
	owners := map[types.UID]bool{object.GetUID(): true}
	opts := meta.ListOptions{LabelSelector: labels.Set{meterNameLabel: job.Name}.String()}
	switch job.Kind {
	case api.KindJob:
		children, err := m.listJobs(ctx, job.Namespace, meta.ListOptions{})
		if err == nil {
			for _, child := range children.Items {
				if jobSetChild(&child) && meta.IsControlledBy(&child, object) {
					owners[child.UID] = true
				}
			}
		}
	case api.KindDevPod:
		children, err := m.listReplicaSets(ctx, job.Namespace, meta.ListOptions{})
		if err == nil {
			for _, child := range children.Items {
				if meta.IsControlledBy(&child, object) {
					owners[child.UID] = true
				}
			}
		}
	}
	pods, err := m.listPods(ctx, job.Namespace, opts)
	if err != nil {
		return nil
	}
	var chosen *core.Pod
	var exit *int32
	for i := range pods.Items {
		pod := &pods.Items[i]
		owner := meta.GetControllerOf(pod)
		if owner == nil || !owners[owner.UID] {
			continue
		}
		code := podStatus(*pod).ExitCode
		if code == nil || (job.Status == "Succeeded" && *code != 0) {
			continue
		}
		if chosen == nil || (*code != 0 && *exit == 0) ||
			((*code == 0) == (*exit == 0) && (chosen.CreationTimestamp.Before(&pod.CreationTimestamp) ||
				(chosen.CreationTimestamp.Equal(&pod.CreationTimestamp) && chosen.Name < pod.Name))) {
			chosen, exit = pod, code
		}
	}
	return exit
}

func jobRecord(object meta.Object, deleted bool) (api.JobRecord, bool) {
	labels := object.GetLabels()
	job := api.JobRecord{
		CloneConfig: decodeCloneConfig(object.GetAnnotations()),
		ObservedAt:  time.Now().UTC(),
		UID:         string(object.GetUID()), Namespace: object.GetNamespace(), Name: object.GetName(),
		Group: labels[groupLabel], Flavor: labels[flavorLabel], Revision: object.GetResourceVersion(),
		CreatedAt: object.GetCreationTimestamp().Time, RunDirectory: object.GetAnnotations()[runDirectoryAnnotation],
	}
	switch obj := object.(type) {
	case *apps.Deployment:
		if labels[managedLabel] != managedValue || labels[kindLabel] != api.KindDevPod {
			return job, false
		}
		// devDeploymentStatus is the Deployment-only truth, so live reads and history records
		// cannot drift; it stays non-terminal because a DevPod never completes.
		info := devInfo(obj)
		job.Kind, job.Status, job.Reason = api.KindDevPod, info.Status, info.StopReason
		job.PodOwnerKey = obj.Annotations[historyOwnerKey]
		job.StoppedPodUID = obj.Annotations[historyStoppedPod]
		if !info.StartedAt.IsZero() {
			job.StartedAt = &info.StartedAt
		}
		if info.StopReason != "" {
			job.FinishedAt = historyTime(obj.Annotations[historyStoppedAt])
		}
		job.LastStoppedAt = historyTime(obj.Annotations[historyStoppedAt])
		job.LastStopReason = obj.Annotations[historyStoppedAt+"-reason"]
	case *unstructured.Unstructured:
		if labels[managedLabel] != managedValue {
			return job, false
		}
		switch obj.GetKind() {
		case jobSetKind:
			job.Kind, job.Status = api.KindJob, describeJobSet(obj).status
			replicas, _, _ := unstructured.NestedSlice(obj.Object, "status", "replicatedJobsStatus")
			for _, raw := range replicas {
				replica, _ := raw.(map[string]any)
				active, _ := replica["active"].(int64)
				if active > 0 && job.Status == "Pending" {
					job.Status = "Running"
				}
			}
			conditions, _, _ := unstructured.NestedSlice(obj.Object, "status", "conditions")
			for _, raw := range conditions {
				c, _ := raw.(map[string]any)
				if c["status"] == "True" && (c["type"] == "Completed" || c["type"] == "Failed") {
					job.Reason, _ = c["reason"].(string)
					stamp, _ := c["lastTransitionTime"].(string)
					job.FinishedAt = historyTime(stamp)
					break
				}
			}
		case "Workflow":
			info := workflowInfo(obj, nil)
			job.Kind, job.Status, job.FinishedAt = api.KindWorkflow, info.Status, info.FinishedAt
			job.Reason, _, _ = unstructured.NestedString(obj.Object, "status", "message")
			if nodes, _, _ := unstructured.NestedMap(obj.Object, "status", "nodes"); job.Status == "Succeeded" || job.Status == "Failed" || job.Status == "Error" {
				for _, raw := range nodes {
					node, _ := raw.(map[string]any)
					if node["type"] != "Pod" {
						continue
					}
					value, _, _ := unstructured.NestedString(node, "outputs", "exitCode")
					if n, err := strconv.ParseInt(value, 10, 32); err == nil {
						code := int32(n)
						if job.Status == "Succeeded" && code != 0 {
							continue
						}
						if job.ExitCode == nil || code > *job.ExitCode {
							job.ExitCode = &code
						}
					}
				}
			}
			stamp, _, _ := unstructured.NestedString(obj.Object, "status", "startedAt")
			job.StartedAt = historyTime(stamp)
		default:
			return job, false
		}
	default:
		return job, false
	}
	job.Terminal = job.Status == "Succeeded" || job.Status == "Failed" || job.Status == "Error"
	if deleted {
		stamp := time.Now().UTC()
		if ts := object.GetDeletionTimestamp(); ts != nil {
			stamp = ts.Time
		}
		job.DeletedAt = &stamp
	}
	if deleted && !job.Terminal {
		job.Status, job.Terminal = "Deleted", true
		if job.Reason == "" {
			job.Reason = "ObjectDeleted"
		}
		job.FinishedAt = job.DeletedAt
	}
	return job, job.UID != "" && job.Group != ""
}

func historyTime(value string) *time.Time {
	t, err := time.Parse(time.RFC3339Nano, value)
	if err != nil || t.IsZero() {
		return nil
	}
	return &t
}
