package k8s

import (
	"context"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/store"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	batch "k8s.io/api/batch/v1"
	core "k8s.io/api/core/v1"
	apie "k8s.io/apimachinery/pkg/api/errors"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	ktesting "k8s.io/client-go/testing"
	"k8s.io/utils/ptr"
)

func TestExportCleansUpInternalJobOnStartupFailure(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	cfg, err := config.Load("../../configs/server.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	cfg.ObjectStorage = config.ObjectStorage{Enabled: true, Endpoint: "https://s3.example.com", PublicEndpoint: "https://s3.example.com"}
	db, err := store.Open(ctx, "sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	u, err := db.UpsertIdentity(ctx, api.UserInfo{Username: "alice", Issuer: "fixture", Subject: "alice"}, true, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	claim := &core.PersistentVolumeClaim{ObjectMeta: meta.ObjectMeta{Name: cfg.Tenant.Workspace.Name, Namespace: u.Namespace, UID: "workspace"}}
	jobName := "heph-export-fixture-1"
	pod := &core.Pod{ObjectMeta: meta.ObjectMeta{Name: "export-pod", Namespace: u.Namespace,
		Labels: map[string]string{"batch.kubernetes.io/job-name": jobName}, OwnerReferences: []meta.OwnerReference{
			{APIVersion: "batch/v1", Kind: "Job", Name: jobName, UID: "export-uid", Controller: ptr.To(true)},
		}}, Status: core.PodStatus{Phase: core.PodFailed, Reason: "fixture startup failure"}}
	client := fake.NewSimpleClientset(claim, pod)
	client.PrependReactor("create", "jobs", func(action ktesting.Action) (bool, runtime.Object, error) {
		action.(ktesting.CreateAction).GetObject().(*batch.Job).UID = "export-uid"
		return false, nil, nil
	})
	transfers := New(client, nil, cfg).Transfers
	if err := transfers.ConfigureData(db); err != nil {
		t.Fatal(err)
	}
	_, err = transfers.transferExport(ctx, nil, api.DataExport{ID: "fixture", Attempts: 1, TenantID: u.ID,
		SourceType: "workspace", SourceName: claim.Name, SourceUID: string(claim.UID), Destination: "s3://output"})
	if err == nil || !strings.Contains(err.Error(), "fixture startup failure") {
		t.Fatalf("transferExport error = %v, want Pod startup failure", err)
	}
	if _, err := client.BatchV1().Jobs(u.Namespace).Get(ctx, jobName, meta.GetOptions{}); !apie.IsNotFound(err) {
		t.Fatalf("lookup after export cleanup = %v, want NotFound", err)
	}
}

func TestExportOutputRetainsTail(t *testing.T) {
	var output exportOutput
	for _, chunk := range []string{strings.Repeat("a", 9000), "S3 upload failed (SlowDown)"} {
		if n, err := output.Write([]byte(chunk)); n != len(chunk) || err != nil {
			t.Fatalf("Write returned %d, %v", n, err)
		}
	}
	if output.buf.Len() != 8<<10 || !strings.HasSuffix(output.buf.String(), "S3 upload failed (SlowDown)") {
		t.Fatalf("output length = %d, missing expected tail or wrong length", output.buf.Len())
	}
	if got := exportFailure(output.buf.String()).Error(); got != "S3 export failed (SlowDown)" {
		t.Fatalf("export failure = %q", got)
	}
}

func TestExportOutputRetainsTailFromReader(t *testing.T) {
	const failure = "S3 upload failed (SlowDown)"
	payload := strings.Repeat("a", 9000) + failure
	// The Kubernetes exec stream is a reader without io.WriterTo.
	reader := io.LimitReader(strings.NewReader(payload), int64(len(payload)))
	var output exportOutput
	if n, err := io.Copy(&output, reader); n != int64(len(payload)) || err != nil {
		t.Fatalf("io.Copy returned %d, %v", n, err)
	}
	if output.buf.Len() != 8<<10 || !strings.HasSuffix(output.buf.String(), failure) {
		t.Fatalf("io.Copy retained %d bytes, want 8192 bytes including the S3 error", output.buf.Len())
	}
}

func TestExportPodStartupFailure(t *testing.T) {
	for _, reason := range []string{"ImagePullBackOff", "ErrImagePull", "CreateContainerConfigError"} {
		t.Run(reason, func(t *testing.T) {
			job := &batch.Job{ObjectMeta: meta.ObjectMeta{Name: "export-job", UID: "export-uid"}}
			pod := &core.Pod{
				ObjectMeta: meta.ObjectMeta{
					Name: "export-pod", Namespace: "tenant",
					Labels:          map[string]string{"batch.kubernetes.io/job-name": job.Name},
					OwnerReferences: []meta.OwnerReference{{UID: job.UID, Controller: ptr.To(true)}},
				},
				Status: core.PodStatus{
					Phase: core.PodPending,
					ContainerStatuses: []core.ContainerStatus{{
						Name: "export",
						State: core.ContainerState{Waiting: &core.ContainerStateWaiting{
							Reason: reason, Message: "helper could not start",
						}},
					}},
				},
			}
			transfers := &Transfers{dependencies: &dependencies{client: fake.NewSimpleClientset(pod)}}
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			_, err := transfers.exportPod(ctx, pod.Namespace, job.Name, job)
			if err == nil || !strings.Contains(err.Error(), reason) || !strings.Contains(err.Error(), "helper could not start") {
				t.Fatalf("exportPod error = %v", err)
			}
		})
	}
}
