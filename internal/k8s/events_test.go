package k8s

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/store"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	apps "k8s.io/api/apps/v1"
	batch "k8s.io/api/batch/v1"
	core "k8s.io/api/core/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/utils/ptr"
)

func TestJobHistorySnapshotAfterSQLDeadline(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "history.db")
	db, err := store.Open(ctx, "sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	lock, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if _, err := lock.ExecContext(ctx, "BEGIN EXCLUSIVE"); err != nil {
		t.Fatal(err)
	}
	client := fake.NewSimpleClientset()
	m := New(client, nil, &config.Config{}).Observer
	m.historyStore = db
	pod := &core.Pod{ObjectMeta: meta.ObjectMeta{UID: "deleted-pod"}}
	code := int32(17)
	started := time.Now()
	if err := m.saveDeletingHistory(ctx, pod, historyEvidence{Namespace: "ns", UID: string(pod.UID), Owner: "job", Pod: true, Exit: &code}, true); err != nil {
		t.Fatal(err)
	}
	if time.Since(started) < 4*time.Second {
		t.Fatal("SQL write did not exhaust its budget")
	}
	items, err := client.CoreV1().ConfigMaps(historyNamespace).List(ctx, meta.ListOptions{})
	if err != nil || len(items.Items) != 1 {
		t.Fatalf("snapshots: %v, %v", items, err)
	}
}

func TestJobHistoryReplaysDeletingJob(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "history.db")
	db, err := store.Open(ctx, "sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	u, err := db.UpsertIdentity(ctx, api.UserInfo{Issuer: "issuer", Subject: "alice", Username: "alice"}, true, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	now := meta.Now()
	clone := api.WorkloadCloneConfig{Image: "pytorch-cpu", Command: []string{"python", "train.py"},
		Bindings: []api.DataBinding{{Type: "artifact", Source: "group/lab/weights@v2", MountPath: "/weights", Mode: "ro"}}}
	set := &unstructured.Unstructured{Object: map[string]any{"apiVersion": jobSetVersion, "kind": jobSetKind,
		"status": map[string]any{"conditions": []any{map[string]any{"type": "Completed", "status": "True"}}}}}
	set.SetName("training")
	set.SetNamespace(u.Namespace)
	set.SetUID("original")
	set.SetDeletionTimestamp(&now)
	set.SetFinalizers([]string{historyFinalizer})
	set.SetLabels(map[string]string{managedLabel: managedValue, groupLabel: "lab", flavorLabel: "small"})
	set.SetAnnotations(map[string]string{cloneConfigAnnotation: encodeCloneConfig(clone)})
	child := &batch.Job{ObjectMeta: meta.ObjectMeta{Name: "training-worker-0", Namespace: u.Namespace, UID: "child",
		OwnerReferences: []meta.OwnerReference{*meta.NewControllerRef(set, schema.GroupVersionKind{Group: "jobset.x-k8s.io", Version: "v1alpha2", Kind: "JobSet"})}},
		Status: batch.JobStatus{StartTime: &now}}
	pod := &core.Pod{
		ObjectMeta: meta.ObjectMeta{Name: "training-pod", Namespace: u.Namespace, UID: "pod",
			DeletionTimestamp: &now, Finalizers: []string{historyFinalizer},
			Labels:          map[string]string{managedLabel: managedValue},
			OwnerReferences: []meta.OwnerReference{*meta.NewControllerRef(child, batch.SchemeGroupVersion.WithKind("Job"))}},
		Status: core.PodStatus{Phase: core.PodSucceeded, ContainerStatuses: []core.ContainerStatus{{
			Name: containerName, State: core.ContainerState{Terminated: &core.ContainerStateTerminated{ExitCode: 0}},
		}}},
	}
	client := fake.NewSimpleClientset(child, pod)
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
		map[schema.GroupVersionResource]string{JobSets: "JobSetList", Workflows: "WorkflowList",
			{Group: "kueue.x-k8s.io", Version: "v1beta1", Resource: "workloads"}: "WorkloadList"}, set)
	cfg := &config.Config{}
	cfg.Tenant.KueueAPIVersion = "kueue.x-k8s.io/v1beta1"
	start := func(db *store.Store) context.CancelFunc {
		run, cancel := context.WithCancel(ctx)
		t.Cleanup(cancel)
		m := New(client, dyn, cfg)
		if err := m.Observer.ConfigureWorkloadCache(run); err != nil {
			t.Fatal(err)
		}
		if err := m.Observer.ConfigureJobHistory(run, db); err != nil {
			t.Fatal(err)
		}
		m.Observer.StartWorkloadCache(run)
		return cancel
	}
	failed := start(db)
	deadline := time.Now().Add(5 * time.Second)
	for {
		pending, err := dyn.Resource(JobSets).Namespace(u.Namespace).Get(ctx, set.GetName(), meta.GetOptions{})
		pendingPod, podErr := client.CoreV1().Pods(u.Namespace).Get(ctx, pod.Name, meta.GetOptions{})
		if err == nil && podErr == nil && len(pending.GetFinalizers()) == 0 && len(pendingPod.Finalizers) == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("finalizer retained during outage: %v, %v", pending, err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	failed()
	if err := dyn.Resource(JobSets).Namespace(u.Namespace).Delete(ctx, set.GetName(), meta.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := client.CoreV1().Pods(u.Namespace).Delete(ctx, pod.Name, meta.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	db, err = store.Open(ctx, "sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	defer start(db)()
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		rows, err := db.JobHistory(ctx, u.ID, "lab", "")
		// Exit code and start time arrive on separate evidence paths; wait for both
		// before asserting, or a slow runner observes the exit first.
		if err == nil && len(rows) != 0 && rows[0].ExitCode != nil && rows[0].StartedAt != nil {
			if err != nil || len(rows) != 1 || rows[0].UID != "original" || rows[0].Status != "Succeeded" || rows[0].DeletedAt == nil {
				t.Fatalf("history: %+v, %v", rows, err)
			}
			if *rows[0].ExitCode != 0 {
				t.Fatalf("replayed exit code: %d", *rows[0].ExitCode)
			}
			// The child Job's start time arrives through the evidence path.
			if !rows[0].StartedAt.Equal(child.Status.StartTime.Time) {
				t.Fatalf("replayed start time = %v, want %v", rows[0].StartedAt, child.Status.StartTime.Time)
			}
			if rows[0].CloneConfig == nil || encodeCloneConfig(*rows[0].CloneConfig) != encodeCloneConfig(clone) {
				t.Fatalf("archived clone config = %+v", rows[0].CloneConfig)
			}
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("history snapshot was not replayed")
}

func TestJobHistoryStartTimeIsTheFirstAttempt(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(ctx, "sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	u, err := db.UpsertIdentity(ctx, api.UserInfo{Issuer: "issuer", Subject: "alice", Username: "alice"}, true, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	first := time.Now().Add(-2 * time.Hour).UTC().Truncate(time.Second)
	if err := db.RecordJob(ctx, api.JobRecord{UID: "restarted", TenantID: u.ID, Group: "lab", Namespace: u.Namespace,
		Name: "train", Kind: api.KindJob, Status: "Running"}); err != nil {
		t.Fatal(err)
	}
	// Each child Job attempt contributes its own start through the owner map;
	// a recreated child starts later and the upsert keeps the earliest.
	if err := db.RecordHistoryOwner(ctx, u.Namespace, "child-1", "restarted"); err != nil {
		t.Fatal(err)
	}
	if err := db.RecordHistoryOwner(ctx, u.Namespace, "child-2", "restarted"); err != nil {
		t.Fatal(err)
	}
	if err := db.RecordHistoryStart(ctx, "child-1", first); err != nil {
		t.Fatal(err)
	}
	if err := db.RecordHistoryStart(ctx, "child-2", first.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := db.RecordJob(ctx, api.JobRecord{UID: "queued", TenantID: u.ID, Group: "lab", Namespace: u.Namespace,
		Name: "waiting", Kind: api.KindJob, Status: "Queued"}); err != nil {
		t.Fatal(err)
	}
	rows, err := db.JobHistory(ctx, u.ID, "lab", "")
	if err != nil {
		t.Fatal(err)
	}
	byUID := map[string]api.JobRecord{}
	for _, row := range rows {
		byUID[row.UID] = row
	}
	if got := byUID["restarted"].StartedAt; got == nil || !got.Equal(first) {
		t.Fatalf("restarted start time = %v, want the first attempt %v", got, first)
	}
	if byUID["queued"].StartedAt != nil {
		t.Fatalf("never-admitted job has a start time: %v", byUID["queued"].StartedAt)
	}
}

func TestSingleReplicaFailureReason(t *testing.T) {
	ctx := t.Context()
	failed := func(parallelism, maxRestarts int64, rules bool, reason, childReason string) (*unstructured.Unstructured, *batch.Job) {
		template := map[string]any{"spec": map[string]any{}}
		if parallelism > 0 {
			template["spec"].(map[string]any)["parallelism"] = parallelism
		}
		policy := map[string]any{"maxRestarts": maxRestarts, "restartStrategy": "Recreate"}
		if rules {
			policy["rules"] = []any{map[string]any{"action": "FailJobSet", "onJobFailureReasons": []any{"DeadlineExceeded"}}}
		}
		set := &unstructured.Unstructured{Object: map[string]any{"apiVersion": jobSetVersion, "kind": jobSetKind,
			"spec": map[string]any{"replicatedJobs": []any{map[string]any{"name": "worker", "replicas": int64(1), "template": template}},
				"failurePolicy": policy},
			"status": map[string]any{"conditions": []any{map[string]any{"type": "Failed", "status": "True", "reason": reason}}}}}
		set.SetName("train")
		set.SetNamespace("u-alice")
		set.SetUID("set-uid")
		set.SetLabels(map[string]string{managedLabel: managedValue, groupLabel: "lab", flavorLabel: "small"})
		child := &batch.Job{ObjectMeta: meta.ObjectMeta{Name: "train-worker-0", Namespace: "u-alice", UID: "child",
			OwnerReferences: []meta.OwnerReference{{APIVersion: jobSetVersion, Kind: jobSetKind, Name: "train", UID: "set-uid", Controller: ptr.To(true)}}},
			Status: batch.JobStatus{Conditions: []batch.JobCondition{{Type: batch.JobFailed, Status: core.ConditionTrue, Reason: childReason}}}}
		return set, child
	}
	for _, tc := range []struct {
		parallelism int64
		maxRestarts int64
		rules       bool
		reason      string
		childReason string
		want        string
	}{
		{1, 0, false, "ReachedMaxRestarts", "BackoffLimitExceeded", "BackoffLimitExceeded"},
		{0, 0, false, "ReachedMaxRestarts", "BackoffLimitExceeded", "BackoffLimitExceeded"}, // unset parallelism defaults to 1
		{2, 0, false, "ReachedMaxRestarts", "BackoffLimitExceeded", "BackoffLimitExceeded"}, // no restart budget: both pods died, nothing restarted
		{2, 3, false, "ReachedMaxRestarts", "BackoffLimitExceeded", "ReachedMaxRestarts"},   // restarts configured and exhausted
		// The deadline rule ends the set with the generic policy-action reason whatever the
		// budget, so the child's DeadlineExceeded refines through.
		{2, 3, true, "FailJobSetFailurePolicyAction", "DeadlineExceeded", "DeadlineExceeded"},
		// A rule-fired set whose children the TTL already removed keeps the generic reason.
		{2, 3, true, "FailJobSetFailurePolicyAction", "DeadlineExceeded", "FailJobSetFailurePolicyAction"},
	} {
		set, child := failed(tc.parallelism, tc.maxRestarts, tc.rules, tc.reason, tc.childReason)
		var objects []runtime.Object
		if !tc.rules || tc.want == "DeadlineExceeded" {
			objects = append(objects, child)
		}
		client := fake.NewSimpleClientset(objects...)
		dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
			map[schema.GroupVersionResource]string{JobSets: "JobSetList"})
		m := New(client, dyn, &config.Config{})
		job, ok := jobRecord(set, false)
		if !ok || job.Reason != tc.reason {
			t.Fatalf("jobRecord = %+v, ok = %v", job, ok)
		}
		m.Jobs.refineFailureReason(ctx, set, &job)
		if job.Reason != tc.want {
			t.Fatalf("parallelism %d maxRestarts %d: reason = %q, want %q", tc.parallelism, tc.maxRestarts, job.Reason, tc.want)
		}
	}
}

func TestTerminalEventsInformer(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(ctx, "sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	u, err := db.UpsertIdentity(ctx, api.UserInfo{Issuer: "issuer", Subject: "alice", Username: "alice"}, true, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	labels := map[string]string{queueLabel: "default", flavorLabel: "small", managedLabel: managedValue, groupLabel: "lab"}
	object := func(name, kind, version string, status map[string]any) *unstructured.Unstructured {
		o := &unstructured.Unstructured{Object: map[string]any{"apiVersion": version, "kind": kind, "status": status}}
		o.SetName(name)
		o.SetNamespace(u.Namespace)
		o.SetUID(types.UID(name))
		o.SetLabels(labels)
		return o
	}
	training := func(uid types.UID) *unstructured.Unstructured {
		o := object("training", "JobSet", "jobset.x-k8s.io/v1alpha2", map[string]any{
			"conditions": []any{map[string]any{"type": "Completed", "status": "True"}},
		})
		o.SetUID(uid)
		return o
	}
	set := object("set", "JobSet", "jobset.x-k8s.io/v1alpha2", map[string]any{
		"conditions": []any{map[string]any{"type": "Failed", "status": "True"}},
	})
	workflow := object("workflow", "Workflow", workflowVersion, map[string]any{"phase": "Error",
		"nodes": map[string]any{"step": map[string]any{"type": "Pod", "phase": "Failed", "outputs": map[string]any{"exitCode": "23"}}}})
	successfulWorkflow := object("successful", "Workflow", workflowVersion, map[string]any{"phase": "Running"})
	now := meta.Now()
	dev := &apps.Deployment{ObjectMeta: meta.ObjectMeta{Name: "dev", Namespace: u.Namespace, UID: "dev",
		DeletionTimestamp: &now, Finalizers: []string{historyFinalizer},
		Labels: map[string]string{managedLabel: managedValue, kindLabel: api.KindDevPod, groupLabel: "lab"}}}
	markDevPodStop(dev, stopDeleted)
	client := fake.NewSimpleClientset(dev)
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
		map[schema.GroupVersionResource]string{JobSets: "JobSetList", Workflows: "WorkflowList", {Group: "kueue.x-k8s.io", Version: "v1beta1", Resource: "workloads"}: "WorkloadList"}, training("original"), set, workflow, successfulWorkflow)
	cfg := &config.Config{}
	cfg.Tenant.KueueAPIVersion = "kueue.x-k8s.io/v1beta1"
	manager := New(client, dyn, cfg)
	manager.Observer.dataStore = db
	if err := manager.Observer.ConfigureWorkloadCache(ctx); err != nil {
		t.Fatal(err)
	}
	if err := manager.Observer.ConfigureJobHistory(ctx, db); err != nil {
		t.Fatal(err)
	}
	manager.Observer.StartWorkloadCache(ctx)
	start := func() func() {
		runCtx, cancel := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() {
			defer close(done)
			manager.Observer.RunPlatformEvents(runCtx)
		}()
		return func() {
			cancel()
			<-done
		}
	}
	waitForEvents := func(count int) []api.PlatformEvent {
		t.Helper()
		deadline := time.Now().Add(3 * time.Second)
		for {
			events, err := db.Events(ctx, u.ID, 0, 10)
			if err != nil {
				t.Fatal(err)
			}
			if len(events) == count {
				return events
			}
			if time.Now().After(deadline) {
				t.Fatalf("got %v, want %d events", events, count)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	stop := start()
	waitForEvents(3)
	stop()
	if err := dyn.Resource(JobSets).Namespace(u.Namespace).Delete(ctx, "training", meta.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := dyn.Resource(JobSets).Namespace(u.Namespace).Create(ctx, training("replacement"), meta.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	historyDeadline := time.Now().Add(5 * time.Second)
	for {
		rows, err := db.JobHistory(ctx, u.ID, "lab", "")
		if err != nil {
			t.Fatal(err)
		}
		status := map[string]string{}
		for _, row := range rows {
			status[row.UID] = row.Status
			if row.UID == "workflow" && (row.ExitCode == nil || *row.ExitCode != 23) {
				t.Fatalf("workflow exit evidence lost without Pod: %+v", row)
			}
			if row.UID == "dev" && (row.DeletedAt == nil || row.LastStopReason != stopDeleted) {
				t.Fatalf("DevPod stop evidence lost: %+v", row)
			}
		}
		if status["original"] == "Succeeded" && status["replacement"] == "Succeeded" &&
			status["set"] == "Failed" && status["workflow"] == "Error" && status["dev"] == "Deleted" {
			break
		}
		if time.Now().After(historyDeadline) {
			t.Fatalf("incomplete workload histories: %v", status)
		}
		time.Sleep(10 * time.Millisecond)
	}
	stop = start()
	defer stop()
	if err := unstructured.SetNestedField(successfulWorkflow.Object, "Succeeded", "status", "phase"); err != nil {
		t.Fatal(err)
	}
	if _, err := dyn.Resource(Workflows).Namespace(u.Namespace).UpdateStatus(ctx, successfulWorkflow, meta.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	counts := map[string]int{}
	for _, event := range waitForEvents(5) {
		counts[event.Kind]++
	}
	if counts["job.succeeded"] != 2 || counts["job.failed"] != 1 || counts["workflow.failed"] != 1 || counts["workflow.succeeded"] != 1 {
		t.Fatalf("unexpected event counts: %v", counts)
	}
}
