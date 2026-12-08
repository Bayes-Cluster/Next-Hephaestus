package k8s

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"time"

	apps "k8s.io/api/apps/v1"
	apie "k8s.io/apimachinery/pkg/api/errors"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/metadata"
	"k8s.io/client-go/tools/cache"
)

const (
	gitCredentialLabel    = "next-hephaestus.io/git-credential"
	gitCredentialExpiry   = "next-hephaestus.io/git-credential-expires-at"
	gitCredentialLifetime = time.Hour
)

var secretsResource = schema.GroupVersionResource{Version: "v1", Resource: "secrets"}

// workloadOwnerLive reports whether an owner reference still names an object that can start
// pods consuming its mounted Secrets: it exists in the informer cache under the same UID, is
// not being deleted and has not reached a terminal state (a JobSet's terminalState, a
// Workflow's Succeeded/Failed/Error phase, or a DevPod Deployment's stop reason). Anything
// the cache cannot answer — not synced yet, a lookup error, a miss that could be a disconnected
// informer — keeps the owner alive, because a caller that cannot see must never delete on a
// guess; only a positively seen finished or replaced owner answers false. A deleted owner's
// Secret is removed by Kubernetes garbage collection, so keeping it on a miss is safe.
func (m *dependencies) workloadOwnerLive(namespace string, owner meta.OwnerReference) bool {
	if m.workloadCache == nil {
		return true
	}
	var informer cache.SharedIndexInformer
	switch {
	case owner.Kind == "Deployment" && owner.APIVersion == "apps/v1":
		informer = m.workloadCache.deployments
	case owner.Kind == jobSetKind && owner.APIVersion == jobSetVersion:
		informer = m.workloadCache.resources[JobSets]
	case owner.Kind == "Workflow" && owner.APIVersion == workflowVersion:
		informer = m.workloadCache.resources[Workflows]
	default:
		return false
	}
	if informer == nil {
		// The resource kind does not exist on this cluster.
		return false
	}
	if !informer.HasSynced() {
		return true
	}
	obj, found, err := informer.GetIndexer().GetByKey(namespace + "/" + owner.Name)
	if err != nil || !found {
		// A miss can be a disconnected informer: keep the Secret.
		return true
	}
	if u, ok := obj.(*unstructured.Unstructured); ok {
		if u.GetDeletionTimestamp() != nil || u.GetUID() != owner.UID {
			return false
		}
		switch owner.Kind {
		case jobSetKind:
			state, _, _ := unstructured.NestedString(u.Object, "status", "terminalState")
			return state == ""
		case "Workflow":
			phase, _, _ := unstructured.NestedString(u.Object, "status", "phase")
			switch phase {
			case "Succeeded", "Failed", "Error":
				return false
			}
			return true
		}
		return true
	}
	if d, ok := obj.(*apps.Deployment); ok {
		return d.DeletionTimestamp == nil && d.UID == owner.UID && devStopReason(d) == ""
	}
	return true
}

// GitCredentialOwnerActive answers the Git credential sweep's owner check for one owner
// reference.
func (m *Observer) GitCredentialOwnerActive(namespace string, owner meta.OwnerReference) bool {
	return m.workloadOwnerLive(namespace, owner)
}

func RunGitCredentialCleanup(ctx context.Context, client metadata.Interface, ownerActive func(namespace string, owner meta.OwnerReference) bool) {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for ctx.Err() == nil {
		sweep, cancel := context.WithTimeout(ctx, 30*time.Second)
		err := deleteExpiredGitCredentials(sweep, client, time.Now(), ownerActive)
		cancel()
		if err != nil && ctx.Err() == nil {
			slog.Warn("Git credential cleanup failed", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func deleteExpiredGitCredentials(ctx context.Context, client metadata.Interface, now time.Time, ownerActive func(namespace string, owner meta.OwnerReference) bool) error {
	var result error
	opts := meta.ListOptions{LabelSelector: gitCredentialLabel + "=true", Limit: 100}
	for {
		page, err := client.Resource(secretsResource).List(ctx, opts)
		if err != nil {
			return errors.Join(result, err)
		}
		for _, secret := range page.Items {
			deadline, err := time.Parse(time.RFC3339, secret.Annotations[gitCredentialExpiry])
			if secret.Labels[gitCredentialLabel] != "true" || err != nil || now.Before(deadline) || secret.UID == "" {
				continue
			}
			owned := false
			var owner meta.OwnerReference
			for _, o := range secret.OwnerReferences {
				if o.UID != "" && ((o.Kind == jobSetKind && o.APIVersion == jobSetVersion) ||
					(o.Kind == "Workflow" && o.APIVersion == workflowVersion) ||
					(o.Kind == "Deployment" && o.APIVersion == "apps/v1")) {
					owned = true
					owner = o
					break
				}
			}
			if !owned {
				continue
			}
			// A workload still queued in Kueue, pending a retry or running later nodes
			// has not cloned yet: extend the credential's retention instead of deleting
			// it out from under the queue.
			if ownerActive != nil && ownerActive(secret.Namespace, owner) {
				extension, err := json.Marshal(map[string]any{"metadata": map[string]any{
					"annotations": map[string]string{gitCredentialExpiry: now.UTC().Add(gitCredentialLifetime).Format(time.RFC3339)}}})
				if err != nil {
					result = errors.Join(result, err)
					continue
				}
				if _, err := client.Resource(secretsResource).Namespace(secret.Namespace).Patch(ctx, secret.Name, types.MergePatchType, extension, meta.PatchOptions{}); err != nil && !apie.IsNotFound(err) && !apie.IsConflict(err) {
					result = errors.Join(result, err)
				}
				continue
			}
			err = client.Resource(secretsResource).Namespace(secret.Namespace).Delete(ctx, secret.Name, meta.DeleteOptions{
				Preconditions: &meta.Preconditions{UID: &secret.UID},
			})
			if err != nil && !apie.IsNotFound(err) && !apie.IsConflict(err) {
				result = errors.Join(result, err)
			}
		}
		if page.Continue == "" {
			return result
		}
		opts.Continue = page.Continue
	}
}
