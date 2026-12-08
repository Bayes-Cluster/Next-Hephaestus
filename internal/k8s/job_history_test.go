package k8s

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/store"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	core "k8s.io/api/core/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
)

func waitQueueLen(t *testing.T, hq *historyQueue, want int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if hq.queue.Len() == want {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("queue length never reached %d (len %d)", want, hq.queue.Len())
}

// TestJobHistoryQueueDedupes pins the key-based queue contract: repeated observations of one
// object stage a single newest write and occupy one queue entry, a failed write keeps its
// closure and comes back under the rate limiter, and a write staged while the worker runs is
// not lost.
func TestJobHistoryQueueDedupes(t *testing.T) {
	ctx := context.Background()
	var ran []string
	run := func(name string) func(context.Context) error {
		return func(context.Context) error { ran = append(ran, name); return nil }
	}

	// Repeated observations of one object supersede each other.
	hq := newHistoryQueue()
	hq.add("a", run("a1"))
	hq.add("a", run("a2"))
	hq.add("b", run("b1"))
	if hq.queue.Len() != 2 {
		t.Fatalf("queue length = %d, want 2 for two distinct objects", hq.queue.Len())
	}
	key, cell, stopped := hq.pop()
	if stopped || key != "a" {
		t.Fatalf("pop = %q stopped = %v, want a", key, stopped)
	}
	if err := cell.write(ctx); err != nil {
		t.Fatal(err)
	}
	if len(ran) != 1 || ran[0] != "a2" {
		t.Fatalf("ran = %v, want only the newest write a2", ran)
	}
	hq.finish(key, cell, nil)
	if _, present := hq.latest["a"]; present {
		t.Fatal("a finished write stayed staged")
	}
	key, cell, _ = hq.pop()
	if key != "b" {
		t.Fatalf("second pop = %q, want b", key)
	}
	hq.finish(key, cell, nil)
	if len(hq.latest) != 0 || hq.queue.Len() != 0 {
		t.Fatalf("drained queue kept latest = %v len = %d", hq.latest, hq.queue.Len())
	}

	// A failed write keeps its closure and returns under the rate limiter.
	hq = newHistoryQueue()
	boom := errors.New("boom")
	hq.add("c", func(context.Context) error { return boom })
	key, cell, _ = hq.pop()
	hq.finish(key, cell, boom)
	if _, present := hq.latest["c"]; !present {
		t.Fatal("a failed write dropped its staged closure")
	}
	waitQueueLen(t, hq, 1)
	key, cell, _ = hq.pop()
	if cell == nil || cell.write(context.Background()) == nil {
		t.Fatal("requeued key lost its staged write")
	}
	hq.finish(key, cell, nil)
	if len(hq.latest) != 0 || hq.queue.Len() != 0 {
		t.Fatalf("recovered queue kept latest = %v len = %d", hq.latest, hq.queue.Len())
	}

	// A write staged between pop and finish survives the older write's success.
	hq = newHistoryQueue()
	hq.add("d", run("d1"))
	key, cell, _ = hq.pop()
	hq.add("d", run("d2"))
	hq.finish(key, cell, nil)
	if _, present := hq.latest["d"]; !present {
		t.Fatal("the mid-flight write was lost")
	}
	waitQueueLen(t, hq, 1)
	key, cell, _ = hq.pop()
	if err := cell.write(ctx); err != nil {
		t.Fatal(err)
	}
	if ran[len(ran)-1] != "d2" {
		t.Fatalf("mid-flight rerun wrote %q, want d2", ran[len(ran)-1])
	}
	hq.finish(key, cell, nil)
	if _, present := hq.latest["d"]; present || hq.queue.Len() != 0 {
		t.Fatal("the rerun write was neither finished nor cleaned")
	}

	// Shutdown stops pop.
	hq.queue.ShutDown()
	if _, _, stopped := hq.pop(); !stopped {
		t.Fatal("pop after shutdown must report stopped")
	}
}

func listSnapshots(t *testing.T, client *fake.Clientset) []core.ConfigMap {
	t.Helper()
	items, err := client.CoreV1().ConfigMaps(historyNamespace).List(context.Background(), meta.ListOptions{LabelSelector: historySnapshotLabel + "=true"})
	if err != nil {
		t.Fatal(err)
	}
	return items.Items
}

func createSnapshot(t *testing.T, client *fake.Clientset, name, data string) {
	t.Helper()
	_, err := client.CoreV1().ConfigMaps(historyNamespace).Create(context.Background(), &core.ConfigMap{
		ObjectMeta: meta.ObjectMeta{Name: name, UID: types.UID("uid-" + name), Labels: map[string]string{historySnapshotLabel: "true"}},
		Data:       map[string]string{"snapshot": data},
	}, meta.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
}

func snapshotExists(t *testing.T, client *fake.Clientset, name string) bool {
	t.Helper()
	_, err := client.CoreV1().ConfigMaps(historyNamespace).Get(context.Background(), name, meta.GetOptions{})
	return err == nil
}

// TestReplayJobHistorySnapshots covers the replay contract: an undecodable snapshot is
// removed in one pass, a snapshot that fails on its own reaches the skip cap even while its
// neighbours succeed every pass, it is retried only on probe passes, and its evidence is
// never deleted on failure.
func TestReplayJobHistorySnapshots(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(ctx, "sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	client := fake.NewSimpleClientset()
	m := &dependencies{client: client, historyStore: db}
	podEvidence, err := json.Marshal(historyEvidence{Namespace: "u-alice", UID: "replayed", Owner: "owner", Pod: true, Created: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	// Decodable, but the job's namespace has no tenant, so every write fails for good.
	jobEvidence, err := json.Marshal(historyEvidence{Job: &api.JobRecord{UID: "flaky", Namespace: "u-ghost",
		Name: "train", Kind: api.KindJob, Status: "Succeeded", Terminal: true}})
	if err != nil {
		t.Fatal(err)
	}
	createSnapshot(t, client, "poison", "{not json")
	createSnapshot(t, client, "good", string(podEvidence))
	createSnapshot(t, client, "flaky", string(jobEvidence))

	failures := make(map[string]int)
	maps := client.CoreV1().ConfigMaps(historyNamespace)

	// One pass removes the undecodable snapshot, replays the good one and counts the
	// first failure of the permanently broken one.
	m.replayPass(ctx, maps, listSnapshots(t, client), failures, false)
	if snapshotExists(t, client, "poison") {
		t.Fatal("the undecodable snapshot survived its pass")
	}
	if snapshotExists(t, client, "good") {
		t.Fatal("the good snapshot was not replayed and removed")
	}
	if failures["flaky"] != 1 || failures["good"] != 0 {
		t.Fatalf("failures = %v, want only flaky at 1", failures)
	}

	// The broken snapshot reaches the skip cap on its own: a neighbour succeeding every
	// pass must not reset its counter.
	for i := 1; i < replaySkipAfter; i++ {
		createSnapshot(t, client, "good", string(podEvidence))
		m.replayPass(ctx, maps, listSnapshots(t, client), failures, false)
		if snapshotExists(t, client, "good") {
			t.Fatalf("pass %d did not replay the good snapshot", i)
		}
	}
	if failures["flaky"] != replaySkipAfter {
		t.Fatalf("flaky failures = %d, want %d", failures["flaky"], replaySkipAfter)
	}
	if !snapshotExists(t, client, "flaky") {
		t.Fatal("the failing snapshot's evidence was deleted")
	}

	// A capped snapshot is skipped outside a probe pass, attempted on one, and its
	// evidence still survives the attempt.
	frozen := failures["flaky"]
	m.replayPass(ctx, maps, listSnapshots(t, client), failures, false)
	if failures["flaky"] != frozen {
		t.Fatal("a capped snapshot was attempted outside a probe pass")
	}
	m.replayPass(ctx, maps, listSnapshots(t, client), failures, true)
	if failures["flaky"] != frozen+1 {
		t.Fatal("a probe pass did not attempt the capped snapshot")
	}
	if !snapshotExists(t, client, "flaky") {
		t.Fatal("the probe pass deleted the failing snapshot's evidence")
	}
}
