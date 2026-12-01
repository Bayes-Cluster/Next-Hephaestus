package k8s

import (
	"context"
	"errors"
	"log/slog"
	"time"

	apie "k8s.io/apimachinery/pkg/api/errors"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/metadata"
)

const (
	gitCredentialLabel    = "next-hephaestus.io/git-credential"
	gitCredentialExpiry   = "next-hephaestus.io/git-credential-expires-at"
	gitCredentialLifetime = time.Hour
)

var secretsResource = schema.GroupVersionResource{Version: "v1", Resource: "secrets"}

func RunGitCredentialCleanup(ctx context.Context, client metadata.Interface) {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for ctx.Err() == nil {
		sweep, cancel := context.WithTimeout(ctx, 30*time.Second)
		err := deleteExpiredGitCredentials(sweep, client, time.Now())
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

func deleteExpiredGitCredentials(ctx context.Context, client metadata.Interface, now time.Time) error {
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
			for _, owner := range secret.OwnerReferences {
				if owner.UID != "" && ((owner.Kind == "Job" && owner.APIVersion == "batch/v1") ||
					(owner.Kind == "JobSet" && owner.APIVersion == "jobset.x-k8s.io/v1alpha2") ||
					(owner.Kind == "Workflow" && owner.APIVersion == workflowVersion)) {
					owned = true
					break
				}
			}
			if !owned {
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
