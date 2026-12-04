package k8s

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/store"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	core "k8s.io/api/core/v1"
	apie "k8s.io/apimachinery/pkg/api/errors"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func (m *dependencies) archiveJobPod(ctx context.Context, pod *core.Pod, owner *meta.OwnerReference) error {
	kind := pod.Labels[kindLabel]
	if owner.Kind != "Job" || (kind != api.KindJob && kind != api.KindJobSet) {
		return nil
	}
	jobUID := string(owner.UID)
	if kind == api.KindJobSet {
		job, err := m.client.BatchV1().Jobs(pod.Namespace).Get(ctx, owner.Name, meta.GetOptions{})
		if err != nil && !apie.IsNotFound(err) {
			return err
		}
		if err == nil && job.UID == owner.UID {
			parent := meta.GetControllerOf(job)
			if parent == nil || parent.Kind != jobSetKind || parent.UID == "" {
				return nil
			}
			jobUID = string(parent.UID)
		} else {
			jobUID, err = m.historyStore.HistoryOwner(ctx, pod.Namespace, jobUID)
			if err != nil {
				return err
			}
			if jobUID == "" {
				return fmt.Errorf("waiting for JobSet ownership of Pod %s", pod.Name)
			}
		}
	}
	pods := m.client.CoreV1().Pods(pod.Namespace)
	current, err := pods.Get(ctx, pod.Name, meta.GetOptions{})
	if apie.IsNotFound(err) || err == nil && current.UID != pod.UID {
		return nil
	}
	if err != nil {
		return err
	}
	statuses := slices.Concat(pod.Status.InitContainerStatuses, pod.Status.ContainerStatuses, pod.Status.EphemeralContainerStatuses)
	var failures error
	expired := current.DeletionTimestamp != nil && !time.Now().Before(current.DeletionTimestamp.Add(historyPodWait))
	for _, status := range statuses {
		for _, previous := range []bool{true, false} {
			state := status.State
			if previous {
				state = status.LastTerminationState
			}
			if state.Terminated == nil && state.Running == nil {
				continue
			}
			reason := ""
			if state.Terminated != nil {
				reason = state.Terminated.Reason
			}
			exists, err := m.historyStore.HasJobLog(ctx, jobUID, string(pod.UID), status.Name, previous)
			if err != nil {
				return err
			}
			if exists {
				continue
			}
			readCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
			current, err := pods.Get(readCtx, pod.Name, meta.GetOptions{})
			var tail []byte
			if err == nil && current.UID != pod.UID {
				cancel()
				return nil
			}
			if err == nil {
				var stream io.ReadCloser
				stream, err = pods.GetLogs(pod.Name, &core.PodLogOptions{Container: status.Name, Previous: previous, Timestamps: true}).Stream(readCtx)
				if err == nil {
					tail, err = readJobLogTail(stream)
					stream.Close()
				}
			}
			after, checkErr := pods.Get(readCtx, pod.Name, meta.GetOptions{})
			cancel()
			if apie.IsNotFound(checkErr) || checkErr == nil && after.UID != pod.UID {
				return nil
			}
			if checkErr != nil {
				err = checkErr
			}
			if err != nil {
				if !expired && !apie.IsNotFound(err) {
					failures = errors.Join(failures, fmt.Errorf("%s logs: %w", status.Name, err))
					continue
				}
				tail = nil
				reason += " (logs unavailable)"
			}
			if err := m.historyStore.RecordJobLog(ctx, jobUID, string(pod.UID), pod.Name, status.Name, previous, reason, tail); err != nil {
				return err
			}
		}
	}
	return failures
}

func readJobLogTail(r io.Reader) ([]byte, error) {
	// Retain one extra byte so the store can distinguish an exact fit from truncation.
	tail := make([]byte, 0, store.JobLogBytes+1)
	buf := make([]byte, 32<<10)
	for {
		n, err := r.Read(buf)
		if overflow := len(tail) + n - cap(tail); overflow > 0 {
			tail = tail[:copy(tail, tail[overflow:])]
		}
		tail = append(tail, buf[:n]...)
		if err == io.EOF {
			return tail, nil
		}
		if err != nil {
			return nil, err
		}
	}
}
