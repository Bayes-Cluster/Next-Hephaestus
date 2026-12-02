package k8s

import (
	"context"
	"io"
	"strings"
	"testing"
	"time"

	batch "k8s.io/api/batch/v1"
	core "k8s.io/api/core/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/utils/ptr"
)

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
