package k8s

import (
	"context"
	"testing"
	"time"

	apie "k8s.io/apimachinery/pkg/api/errors"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	metadatafake "k8s.io/client-go/metadata/fake"
)

func TestDeleteExpiredGitCredentials(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC()
	secret := func(name string, managed bool, expires time.Time) *meta.PartialObjectMetadata {
		o := &meta.PartialObjectMetadata{
			TypeMeta: meta.TypeMeta{APIVersion: "v1", Kind: "Secret"},
			ObjectMeta: meta.ObjectMeta{Name: name, Namespace: "u-alice", UID: "secret-uid",
				Annotations:     map[string]string{gitCredentialExpiry: expires.Format(time.RFC3339)},
				OwnerReferences: []meta.OwnerReference{{APIVersion: "jobset.x-k8s.io/v1alpha2", Kind: "JobSet", Name: "training", UID: "job-uid"}},
			},
		}
		if managed {
			o.Labels = map[string]string{gitCredentialLabel: "true"}
		}
		return o
	}
	scheme := runtime.NewScheme()
	workflow := secret("expired-workflow", true, now.Add(-time.Minute))
	workflow.OwnerReferences[0].APIVersion = workflowVersion
	workflow.OwnerReferences[0].Kind = "Workflow"
	scheme.AddKnownTypeWithName(schema.GroupVersionKind{Version: "v1", Kind: "Secret"}, &meta.PartialObjectMetadata{})
	client := metadatafake.NewSimpleMetadataClient(scheme,
		secret("expired", true, now.Add(-time.Minute)),
		secret("current", true, now.Add(time.Minute)),
		secret("unmanaged", false, now.Add(-time.Minute)),
		workflow,
	)
	if err := deleteExpiredGitCredentials(ctx, client, now); err != nil {
		t.Fatal(err)
	}
	secrets := client.Resource(secretsResource).Namespace("u-alice")
	if _, err := secrets.Get(ctx, "expired", meta.GetOptions{}); !apie.IsNotFound(err) {
		t.Fatalf("expired Secret lookup = %v", err)
	}
	if _, err := secrets.Get(ctx, "expired-workflow", meta.GetOptions{}); !apie.IsNotFound(err) {
		t.Fatalf("expired Workflow Secret lookup = %v", err)
	}
	for _, name := range []string{"current", "unmanaged"} {
		if _, err := secrets.Get(ctx, name, meta.GetOptions{}); err != nil {
			t.Errorf("%s Secret lookup = %v", name, err)
		}
	}
}
