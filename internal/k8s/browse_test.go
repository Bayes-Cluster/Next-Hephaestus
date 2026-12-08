package k8s

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	batch "k8s.io/api/batch/v1"
	core "k8s.io/api/core/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

// TestStreamFinishedJob pins the bounded wait: the Job controller deletes a finished Job's
// active pods, so a helper Job that turned terminal without ever producing a pod (a claim that
// never mounts, for instance) must end the download with UNAVAILABLE. Without the Job check
// the wait spins on the pod ticker forever, holding one of the four browse slots.
func TestStreamFinishedJob(t *testing.T) {
	client := fake.NewSimpleClientset()
	transfers := &Transfers{dependencies: &dependencies{client: client}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, _, err := transfers.stream(ctx, "u-alice", "artifacts-private", "base", "out/weights.bin")
		done <- err
	}()
	// The fake cluster runs no controllers, so no pod ever appears. Mark the helper Job failed
	// once it exists, the way the Job controller records BackoffLimitExceeded.
	jobs := client.BatchV1().Jobs("u-alice")
	marked := false
	for range 100 {
		list, err := jobs.List(context.Background(), meta.ListOptions{})
		if err == nil && len(list.Items) == 1 {
			job := list.Items[0]
			job.Status.Conditions = append(job.Status.Conditions, batch.JobCondition{
				Type:               batch.JobFailed,
				Status:             core.ConditionTrue,
				Reason:             "BackoffLimitExceeded",
				Message:            "fixture: helper Job gave up",
				LastTransitionTime: meta.Now(),
			})
			if _, err := jobs.UpdateStatus(context.Background(), &job, meta.UpdateOptions{}); err == nil {
				marked = true
				break
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !marked {
		t.Fatal("the fixture never marked the helper Job failed")
	}
	select {
	case err := <-done:
		var detail api.Error
		if !errors.As(err, &detail) || detail.Code != "UNAVAILABLE" {
			t.Fatalf("finished helper Job: %v", err)
		}
		if ctx.Err() != nil {
			t.Fatal("the wait ended on the context, not the finished Job")
		}
	case <-time.After(15 * time.Second):
		cancel()
		<-done
		t.Fatal("the download wait outlived its finished helper Job")
	}
}
