package k8s

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"log/slog"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	core "k8s.io/api/core/v1"
	apie "k8s.io/apimachinery/pkg/api/errors"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	corev1 "k8s.io/client-go/kubernetes/typed/core/v1"
)

var historyNamespace = config.PlatformNamespace()

const historySnapshotLabel = "next-hephaestus.io/history-snapshot"

type historyEvidence struct {
	Job                   *api.JobRecord
	Namespace, UID, Owner string
	Pod                   bool
	Created               time.Time
	Exit                  *int32
	Start                 *time.Time
}

func (m *dependencies) writeHistoryEvidence(ctx context.Context, e historyEvidence) error {
	switch {
	case e.Job != nil:
		return m.persistJobHistory(ctx, *e.Job)
	case e.Pod:
		return m.historyStore.RecordHistoryPodEvidence(ctx, e.Namespace, e.UID, e.Owner, e.Created, e.Exit)
	default:
		if err := m.historyStore.RecordHistoryOwner(ctx, e.Namespace, e.UID, e.Owner); err != nil {
			return err
		}
		if e.Start != nil {
			return m.historyStore.RecordHistoryStart(ctx, e.UID, *e.Start)
		}
		return nil
	}
}

func (m *dependencies) saveDeletingHistory(ctx context.Context, obj meta.Object, e historyEvidence, deleted bool) error {
	sqlCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	err := m.writeHistoryEvidence(sqlCtx, e)
	cancel()
	if err != nil {
		if !deleted && obj.GetDeletionTimestamp() == nil {
			return err
		}
		body, err := json.Marshal(e)
		if err != nil {
			return err
		}
		key := body
		if e.Job != nil {
			job := *e.Job
			job.ObservedAt = time.Time{}
			e.Job = &job
			key, err = json.Marshal(e)
			if err != nil {
				return err
			}
		}
		digest := sha256.Sum256(key)
		kubeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		_, err = m.client.CoreV1().ConfigMaps(historyNamespace).Create(kubeCtx, &core.ConfigMap{
			ObjectMeta: meta.ObjectMeta{Name: fmt.Sprintf("job-history-%x", digest), Labels: map[string]string{historySnapshotLabel: "true"}},
			Data:       map[string]string{"snapshot": string(body)},
		}, meta.CreateOptions{})
		if err != nil && !apie.IsAlreadyExists(err) {
			return err
		}
	}
	return m.acknowledgeHistory(ctx, obj)
}

const (
	// A snapshot that fails this many consecutive passes is skipped: a permanently broken
	// snapshot must not retry and log forever. The evidence itself is never deleted on
	// failure, so a long database outage cannot lose it.
	replaySkipAfter = 10
	// Every Nth successful-list pass retries the skipped snapshots once, so recovery after
	// an outage never waits on a write that stopped being attempted.
	replayProbeEvery = 16
)

func (m *dependencies) replayJobHistory(ctx context.Context) {
	maps := m.client.CoreV1().ConfigMaps(historyNamespace)
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	var cursor string
	failures := make(map[string]int)
	pass := 0
	for ctx.Err() == nil {
		attempt, cancel := context.WithTimeout(ctx, 10*time.Second)
		items, err := maps.List(attempt, meta.ListOptions{LabelSelector: historySnapshotLabel + "=true", Limit: 100, Continue: cursor})
		if err == nil {
			cursor = items.Continue
			pass++
			m.replayPass(attempt, maps, items.Items, failures, pass%replayProbeEvery == 0)
		} else {
			slog.Error("list job history snapshots", "error", err)
			cursor = ""
		}
		cancel()
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// replayPass replays one listed page. An undecodable snapshot is removed: it can never
// succeed, and keeping it would retry every pass. A write that fails repeatedly is skipped
// after replaySkipAfter failures of its own, and only its own counter clears on success —
// another snapshot succeeding says nothing about this one, so a permanently broken snapshot
// still reaches the cap while its neighbours keep replaying. The next probe pass retries
// the skipped snapshot.
func (m *dependencies) replayPass(ctx context.Context, maps corev1.ConfigMapInterface, items []core.ConfigMap, failures map[string]int, probe bool) {
	for _, cm := range items {
		if !probe && failures[cm.Name] >= replaySkipAfter {
			continue
		}
		var e historyEvidence
		if err := json.Unmarshal([]byte(cm.Data["snapshot"]), &e); err != nil {
			slog.Error("decode job history snapshot, removing it", "name", cm.Name, "error", err)
			if err := maps.Delete(ctx, cm.Name, meta.DeleteOptions{Preconditions: &meta.Preconditions{UID: &cm.UID}}); err != nil && !apie.IsNotFound(err) {
				slog.Error("remove undecodable job history snapshot", "name", cm.Name, "error", err)
			}
			continue
		}
		if err := m.writeHistoryEvidence(ctx, e); err != nil {
			failures[cm.Name]++
			switch {
			case failures[cm.Name] == replaySkipAfter:
				slog.Error("job history snapshot keeps failing, skipping until the next probe pass", "name", cm.Name, "error", err)
			case failures[cm.Name] < replaySkipAfter:
				slog.Error("replay job history snapshot", "name", cm.Name, "error", err)
			}
			continue
		}
		delete(failures, cm.Name)
		if err := maps.Delete(ctx, cm.Name, meta.DeleteOptions{Preconditions: &meta.Preconditions{UID: &cm.UID}}); err != nil && !apie.IsNotFound(err) {
			slog.Error("remove job history snapshot", "error", err)
		}
	}
}
