package k8s

import (
	"context"
	"log/slog"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	kmeta "k8s.io/apimachinery/pkg/api/meta"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
)

// inputsPendingAnnotation marks a Workflow whose two-phase submission armed the suspend before
// its inputs transferred. Kueue also suspends unadmitted Workflows, but it never touches
// annotations, so only this marker says the submission was interrupted mid-flight.
const inputsPendingAnnotation = "next-hephaestus.io/inputs-pending"

// submissionSweepThreshold is how long an inputs-pending Workflow may wait before the sweep
// declares the submission interrupted.
const submissionSweepThreshold = 10 * time.Minute

// sweepRetryInterval is how often the sweep looks again after it found no Workflow resource
// on the cluster — for example when Argo Workflows is not installed.
const sweepRetryInterval = 10 * time.Minute

// RunWorkflowSubmissionSweep fails the submissions a server crash abandoned: a Workflow that
// still carries the inputs-pending marker and its suspend well past the threshold can never
// receive its inputs, because the transfers are creates, not applies, and nobody knows whether
// they are complete. The Workflow is recorded Failed with the reason and deleted through the
// same cleanup the submit rollback uses. It is never resumed.
func (m *WorkflowService) RunWorkflowSubmissionSweep(ctx context.Context) {
	if m.historyStore == nil {
		return
	}
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := m.sweepInterruptedSubmissions(ctx); err != nil {
				slog.Error("workflow submission sweep", "error", err)
			}
		}
	}
}

func (m *WorkflowService) sweepInterruptedSubmissions(ctx context.Context) error {
	// A cluster without the Workflow resource at all — Argo Workflows not installed — has
	// nothing to sweep. Warn once, then look again no more often than the retry interval,
	// without error logs; any other list error keeps today's ERROR.
	if last := m.sweepNoResource.Load(); last != 0 && time.Since(time.Unix(last, 0)) < sweepRetryInterval {
		return nil
	}
	list, err := m.dynamic.Resource(Workflows).List(ctx, meta.ListOptions{
		LabelSelector: labels.Set{managedLabel: managedValue}.String()})
	if err != nil {
		if kmeta.IsNoMatchError(err) || apierrors.IsNotFound(err) {
			if m.sweepNoResource.CompareAndSwap(0, time.Now().Unix()) {
				slog.Warn("workflow submission sweep found no Workflow resource on the cluster; " +
					"it will look again every " + sweepRetryInterval.String())
			}
			m.sweepNoResource.Store(time.Now().Unix())
			return nil
		}
		return err
	}
	threshold := time.Now().Add(-submissionSweepThreshold)
	for i := range list.Items {
		obj := &list.Items[i]
		if obj.GetDeletionTimestamp() != nil || obj.GetAnnotations()[inputsPendingAnnotation] == "" {
			continue
		}
		suspended, _, _ := unstructured.NestedBool(obj.Object, "spec", "suspend")
		if !suspended || obj.GetCreationTimestamp().Time.After(threshold) {
			continue
		}
		if err := m.failInterruptedSubmission(ctx, obj); err != nil {
			slog.Error("fail interrupted workflow submission", "workflow", obj.GetName(),
				"namespace", obj.GetNamespace(), "error", err)
		}
	}
	return nil
}

func (m *WorkflowService) failInterruptedSubmission(ctx context.Context, obj *unstructured.Unstructured) error {
	// The record is built explicitly: jobRecord alone derives Pending for a suspended
	// Workflow, and the user must see why theirs never ran.
	job, ok := jobRecord(obj, false)
	if !ok {
		return nil
	}
	job.Status, job.Terminal = "Failed", true
	job.Reason = "SubmissionInterrupted"
	now := time.Now().UTC()
	job.FinishedAt = &now
	if err := m.persistJobHistory(ctx, job); err != nil {
		m.enqueueHistory(job)
	}
	// The informer's later Deleted write keeps this record: mergeJobHistory prefers a terminal
	// row that is not Deleted over a Deleted one in either write order.
	if tenant, err := m.historyStore.TenantByNamespace(ctx, obj.GetNamespace()); err == nil {
		event := api.PlatformEvent{ResourceKind: api.KindWorkflow, ResourceName: obj.GetName(),
			Kind: "workflow.failed", Severity: "warning", Title: "Workflow submission interrupted",
			Message: "The server was interrupted while the workflow's inputs transferred, so it never started. Submit it again."}
		if err := m.historyStore.RecordEvent(ctx, tenant.ID, "terminal:workflow:"+string(obj.GetUID()), event); err != nil {
			slog.Error("record interrupted submission event", "workflow", obj.GetName(), "error", err)
		}
	} else {
		slog.Error("record interrupted submission history", "workflow", obj.GetName(), "error", err)
	}
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	return m.dynamic.Resource(Workflows).Namespace(obj.GetNamespace()).Delete(cleanup, obj.GetName(), workflowDeleteOptions(obj))
}
