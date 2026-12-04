package k8s

import (
	"errors"
	"testing"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/utils/ptr"
)

func TestImportReusesInternalJobForSameSource(t *testing.T) {
	ctx := t.Context()
	cfg, err := config.Load("../../configs/server.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	const ns = "u-alice"
	client := fake.NewSimpleClientset()
	transfers := New(client, nil, cfg).Transfers
	version := api.ArtifactVersion{ID: "fixture", Type: "dataset", Name: "training", Version: 1}
	const name = "artifact-import-fixture"
	for range 2 {
		got, err := transfers.ImportArtifact(groupContext(ctx), "alice", ns, "workspace:incoming", version)
		if err != nil || got != name {
			t.Fatalf("ImportArtifact = %q, %v, want %q", got, err, name)
		}
	}
	_, err = transfers.ImportArtifact(groupContext(ctx), "alice", ns, "workspace:different", version)
	var detail api.Error
	if !errors.As(err, &detail) || detail.Code != "CONFLICT" {
		t.Fatalf("ImportArtifact from a different source = %v, want CONFLICT", err)
	}
	job, err := client.BatchV1().Jobs(ns).Get(ctx, name, meta.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !ptr.Deref(job.Spec.Suspend, false) || job.Labels[queueLabel] != config.QueueName("lab") || job.Labels[groupLabel] != "lab" {
		t.Fatalf("import helper is not queued for admission: suspend = %v, labels = %v", job.Spec.Suspend, job.Labels)
	}
}
