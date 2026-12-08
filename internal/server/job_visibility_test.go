package server

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/store"
	"io"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/auth"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/k8s"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/tenant"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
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

func TestUserJobVisibility(t *testing.T) {
	const ns, group = "u-alice", "lab"
	cfg, err := config.Load("../../configs/server.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Datasets = nil
	cfg.Auth.DevStaticTokens = map[string]string{"alice-token": "alice", "bob-token": "bob"}
	verifier, err := auth.NewStaticVerifier(cfg.Auth)
	if err != nil {
		t.Fatal(err)
	}
	db := phase4Store(t)
	alice := joinGroup(t, db, "alice", group)
	bob := joinGroup(t, db, "bob", "other")
	if err := db.SetGroupMember(t.Context(), api.UserInfo{Role: "admin"}, "other", alice.ID, "member"); err != nil {
		t.Fatal(err)
	}
	if err := db.SetGroupMember(t.Context(), api.UserInfo{Role: "admin"}, group, bob.ID, "member"); err != nil {
		t.Fatal(err)
	}
	job := func(name string, labels map[string]string) *batch.Job {
		return &batch.Job{ObjectMeta: meta.ObjectMeta{Name: name, Namespace: ns, UID: types.UID(name), Labels: labels},
			Status: batch.JobStatus{Active: 1}}
	}
	userLabels := map[string]string{"next-hephaestus.io/flavor": "cpu-small", "next-hephaestus.io/group": group}
	jobSetObject := func(name, uid string, status map[string]any) *unstructured.Unstructured {
		o := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "jobset.x-k8s.io/v1alpha2", "kind": "JobSet", "spec": map[string]any{"suspend": false}}}
		o.SetName(name)
		o.SetNamespace(ns)
		o.SetUID(types.UID(uid))
		merged := map[string]string{"next-hephaestus.io/managed-by": "next-hephaestus"}
		for k, v := range userLabels {
			merged[k] = v
		}
		o.SetLabels(merged)
		if status != nil {
			o.Object["status"] = status
		}
		return o
	}
	userJob := jobSetObject("train", "train", nil)
	finished := jobSetObject("finished", "finished", map[string]any{
		"conditions": []any{map[string]any{"type": "Completed", "status": "True"}}})
	exportJob := job("heph-export-fixture-1", nil)
	importJob := job("artifact-import-fixture", map[string]string{"kueue.x-k8s.io/queue-name": config.QueueName(group)})
	child := job("distributed-worker-0", userLabels)
	child.OwnerReferences = []meta.OwnerReference{{APIVersion: "jobset.x-k8s.io/v1alpha2", Kind: "JobSet", Name: "distributed", UID: "distributed-uid", Controller: ptr.To(true)}}
	trainChild := job("train-worker-0", userLabels)
	trainChild.OwnerReferences = []meta.OwnerReference{{APIVersion: "jobset.x-k8s.io/v1alpha2", Kind: "JobSet", Name: "train", UID: "train", Controller: ptr.To(true)}}
	pod := func(j *batch.Job) *core.Pod {
		return &core.Pod{ObjectMeta: meta.ObjectMeta{Name: j.Name + "-pod", Namespace: ns,
			OwnerReferences: []meta.OwnerReference{{APIVersion: "batch/v1", Kind: "Job", Name: j.Name, UID: j.UID, Controller: ptr.To(true)}}},
			Status: core.PodStatus{Phase: core.PodRunning}}
	}
	worker := pod(child)
	worker.Labels = map[string]string{"jobset.sigs.k8s.io/jobset-name": "distributed"}
	trainPod := pod(trainChild)
	trainPod.Labels = map[string]string{"jobset.sigs.k8s.io/jobset-name": "train"}
	client := fake.NewSimpleClientset(exportJob, importJob, child, trainChild, pod(exportJob), pod(importJob), worker, trainPod)
	resource := func(version, kind, namespace, name string) *unstructured.Unstructured {
		obj := &unstructured.Unstructured{Object: map[string]any{"apiVersion": version, "kind": kind}}
		obj.SetName(name)
		obj.SetNamespace(namespace)
		return obj
	}
	set := resource("jobset.x-k8s.io/v1alpha2", "JobSet", ns, "distributed")
	set.SetUID("distributed-uid")
	set.SetLabels(map[string]string{"next-hephaestus.io/group": group})
	cluster := resource(cfg.Tenant.KueueAPIVersion, "ClusterQueue", "", cfg.Tenant.DefaultClusterQueue)
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		k8s.JobSets: "JobSetList", k8s.Workflows: "WorkflowList", tenant.KueueResource(cfg.Tenant.KueueAPIVersion, "workloads"): "WorkloadList",
	}, userJob, finished, set, cluster, localQueue(cfg.Tenant.KueueAPIVersion, ns, group, cfg.Tenant.DefaultClusterQueue))
	logs := logSource(func(_ context.Context, _ string, pod string, opts core.PodLogOptions) (io.ReadCloser, error) {
		if pod == "finished-pod" {
			if opts.Timestamps {
				return io.NopCloser(strings.NewReader("2026-12-02T12:00:00Z live retry\n")), nil
			}
			return io.NopCloser(strings.NewReader("live retry\n")), nil
		}
		t.Errorf("opened logs for hidden Pod %s", pod)
		return nil, fmt.Errorf("unexpected log request")
	})
	h := New(cfg, verifier, tenant.New(client, dyn, cfg), k8s.New(client, dyn, cfg), logs, nil, Options{Store: db})
	request := func(t *testing.T, method, path string, status int, body string) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, path, nil)
		r.Header.Set("Authorization", "Bearer alice-token")
		return checkRequest(t, h, r, status, body)
	}

	t.Run("list and usage", func(t *testing.T) {
		w := request(t, "GET", "/api/v1/jobs", 200, "")
		var jobs []api.JobInfo
		if err := json.Unmarshal(w.Body.Bytes(), &jobs); err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, j := range jobs {
			names = append(names, j.Name)
			if j.Name == "distributed" && (j.Kind != api.KindJob || j.Status != "Running" || len(j.Pods) != 1 || j.Pods[0].Name != worker.Name) {
				t.Errorf("JobSet aggregate = %+v", j)
			}
		}
		slices.Sort(names)
		if !slices.Equal(names, []string{"distributed", "finished", "train"}) {
			t.Errorf("listed jobs = %v", names)
		}
		w = request(t, "GET", "/api/v1/usage", 200, "")
		var usage api.UsageSummary
		if err := json.Unmarshal(w.Body.Bytes(), &usage); err != nil {
			t.Fatal(err)
		}
		if usage.ActiveJobs != 2 {
			t.Errorf("active_jobs = %d, want 2", usage.ActiveJobs)
		}
	})
	request(t, "GET", "/api/v1/jobs/distributed", 200, worker.Name)
	t.Run("history after pod and job deletion", func(t *testing.T) {
		completed := jobSetObject("train", "previous-train", map[string]any{
			"conditions": []any{map[string]any{"type": "Completed", "status": "True", "reason": "Complete"}}})
		now := time.Now()
		deleting := meta.NewTime(now)
		completed.SetCreationTimestamp(meta.NewTime(now.Add(-time.Minute)))
		completed.SetDeletionTimestamp(&deleting)
		completedChild := job("train-worker-0", userLabels)
		completedChild.UID = "previous-child"
		completedChild.OwnerReferences = []meta.OwnerReference{{APIVersion: "jobset.x-k8s.io/v1alpha2", Kind: "JobSet", Name: "train", UID: "previous-train", Controller: ptr.To(true)}}
		completedPod := pod(completedChild)
		completedPod.Name = "previous-train-pod"
		completedPod.UID = "previous-pod"
		completedPod.Labels = map[string]string{"next-hephaestus.io/managed-by": "next-hephaestus"}
		completedPod.Status = core.PodStatus{Phase: core.PodSucceeded, ContainerStatuses: []core.ContainerStatus{{
			Name: "workload", State: core.ContainerState{Terminated: &core.ContainerStateTerminated{ExitCode: 0}},
		}}}
		cleanupDyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
			map[schema.GroupVersionResource]string{k8s.JobSets: "JobSetList", k8s.Workflows: "WorkflowList",
				tenant.KueueResource(cfg.Tenant.KueueAPIVersion, "workloads"): "WorkloadList"}, completed)
		cleanupClient := fake.NewSimpleClientset(completedChild, completedPod)
		observer := k8s.New(cleanupClient, cleanupDyn, cfg).Observer
		run, cancel := context.WithCancel(t.Context())
		defer cancel()
		if err := observer.ConfigureWorkloadCache(run); err != nil {
			t.Fatal(err)
		}
		if err := observer.ConfigureJobHistory(run, db); err != nil {
			t.Fatal(err)
		}
		observer.StartWorkloadCache(run)
		for deadline := now.Add(5 * time.Second); ; {
			records, err := db.JobHistory(run, alice.ID, group, string(completed.GetUID()))
			if err != nil {
				t.Fatal(err)
			}
			if len(records) == 1 && records[0].ExitCode != nil && records[0].DeletedAt != nil {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("cleanup evidence not persisted: %+v", records)
			}
			time.Sleep(10 * time.Millisecond)
		}
		for _, record := range []api.JobRecord{
			{UID: "unknown-exit", TenantID: alice.ID, Group: group, Namespace: ns, Name: "unknown", Kind: api.KindJob, Status: "Failed", Terminal: true, CreatedAt: now.Add(-time.Hour), DeletedAt: &now,
				CloneConfig: &api.WorkloadCloneConfig{Image: "pytorch", Command: []string{"true"}, Replicas: ptr.To(int32(2))}},
			{UID: "hidden-group", TenantID: alice.ID, Group: "hidden", Namespace: ns, Name: "hidden", Kind: api.KindJob, Status: "Failed", Terminal: true, CreatedAt: now, DeletedAt: &now},
			{UID: "other-tenant", TenantID: "bob", Group: group, Namespace: "u-bob", Name: "private", Kind: api.KindJob, Status: "Failed", Terminal: true, CreatedAt: now, DeletedAt: &now},
		} {
			if err := db.RecordJob(t.Context(), record); err != nil {
				t.Fatal(err)
			}
		}
		if err := cleanupDyn.Resource(k8s.JobSets).Namespace(ns).Delete(run, completed.GetName(), meta.DeleteOptions{}); err != nil {
			t.Fatal(err)
		}
		if err := cleanupClient.CoreV1().Pods(ns).Delete(run, completedPod.Name, meta.DeleteOptions{}); err != nil {
			t.Fatal(err)
		}
		w := request(t, "GET", "/api/v1/jobs?history=true", 200, `"uid":"previous-train"`)
		var rows []map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &rows); err != nil {
			t.Fatal(err)
		}
		byUID := map[any]map[string]any{}
		for _, row := range rows {
			byUID[row["uid"]] = row
		}
		if len(rows) != 5 || byUID["train"]["name"] != "train" || byUID["previous-train"]["name"] != "train" ||
			byUID["previous-train"]["exit_code"] != float64(0) || byUID["unknown-exit"]["exit_code"] != nil ||
			byUID["unknown-exit"]["replicas"] != float64(2) ||
			byUID["hidden-group"] != nil || byUID["other-tenant"] != nil {
			t.Fatalf("unexpected merged history: %+v", rows)
		}
		if clone, ok := byUID["unknown-exit"]["clone_config"].(map[string]any); !ok || clone["image"] != "pytorch" {
			t.Fatalf("history row without clone config: %+v", byUID["unknown-exit"])
		}
		request(t, "GET", "/api/v1/jobs?history=true&status=succeeded&limit=1", 200, `"uid":"previous-train"`)
		for _, suffix := range []string{"", "/wait", "/metrics"} {
			request(t, "GET", "/api/v1/jobs/train"+suffix+"?uid=previous-train&timeout_seconds=1", 409, "Job instance changed")
		}
		request(t, "DELETE", "/api/v1/jobs/train?uid=previous-train", 409, "Job instance changed")
		request(t, "GET", "/api/v1/jobs/train", 200, `"uid":"train"`)
		first := request(t, "GET", "/api/v1/jobs?history=true&limit=1", 200, "")
		var page []api.JobInfo
		if err := json.Unmarshal(first.Body.Bytes(), &page); err != nil || len(page) != 1 || page[0].Cursor == "" {
			t.Fatalf("first page: %+v, %v", page, err)
		}
		second := request(t, "GET", "/api/v1/jobs?history=true&limit=1&after="+page[0].Cursor, 200, "")
		previous := page[0].UID
		if err := json.Unmarshal(second.Body.Bytes(), &page); err != nil || len(page) != 1 || page[0].UID == previous {
			t.Fatalf("second page: %+v, %v", page, err)
		}
	})
	request(t, "GET", "/api/v1/jobs/finished/wait?timeout_seconds=1", 200, "Succeeded")
	t.Run("JobLogArchive", func(t *testing.T) {
		ctx := t.Context()
		job := api.JobRecord{UID: string(finished.GetUID()), Name: finished.GetName(), Namespace: ns, TenantID: alice.ID, Group: group, Kind: api.KindJob, Terminal: true, Status: "Succeeded"}
		if err := db.RecordJob(ctx, job); err != nil {
			t.Fatal(err)
		}
		data := strings.Repeat("x", store.JobLogBytes) + "\n2026-12-02T12:00:00Z archived diagnostic\n"
		if err := db.RecordJobLog(ctx, job.UID, "finished-pod-uid", "finished-pod", "init", false, "OOMKilled", []byte(data)); err != nil {
			t.Fatal(err)
		}
		path := "/api/v1/jobs/finished/logs?group=lab"
		request(t, "GET", path, 200, "archived diagnostic")
		retry := &core.Pod{ObjectMeta: meta.ObjectMeta{Name: "finished-pod", Namespace: ns, UID: "retry-uid",
			Labels: map[string]string{"jobset.sigs.k8s.io/jobset-name": "finished"}}}
		if _, err := client.CoreV1().Pods(ns).Create(ctx, retry, meta.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
		if err := db.RecordJobLog(ctx, job.UID, "old-retry", "earlier-pod", "main", false, "", []byte("earlier failed retry\n")); err != nil {
			t.Fatal(err)
		}
		w := request(t, "GET", path, 200, "finished-pod/retry-uid")
		for _, want := range []string{"live retry", "archived diagnostic", "finished-pod/finished-pod-uid", "earlier failed retry"} {
			if !strings.Contains(w.Body.String(), want) {
				t.Errorf("missing %q in %s", want, w.Body)
			}
		}
		request(t, "GET", path+"&pod=finished-pod&pod_uid=finished-pod-uid", 200, "archived diagnostic")
		request(t, "GET", path+"&pod=finished-pod&pod_uid=retry-uid", 200, "live retry")
		records := path + "&uid=" + job.UID + "&format=records&pod=finished-pod"
		request(t, "GET", records, 400, "record logs require one Pod UID")
		for _, attempt := range []struct{ uid, want, unwanted string }{
			{"finished-pod-uid", "archived diagnostic", "live retry"},
			{"retry-uid", "live retry", "archived diagnostic"},
		} {
			w := request(t, "GET", records+"&pod_uid="+attempt.uid, 200, attempt.want)
			if strings.Contains(w.Body.String(), attempt.unwanted) {
				t.Fatalf("records for %s included another Pod: %s", attempt.uid, w.Body)
			}
		}
		client.ClearActions()
		request(t, "GET", "/api/v1/jobs/finished/logs?group=other", 404, "NOT_FOUND")
		for _, action := range client.Actions() {
			if action.GetResource().Resource == "pods" {
				t.Fatal("wrong group queried Pods")
			}
		}
		other := finished.DeepCopy()
		other.SetLabels(map[string]string{"next-hephaestus.io/flavor": "cpu-small", "next-hephaestus.io/group": "other",
			"next-hephaestus.io/managed-by": "next-hephaestus"})
		if err := dyn.Resource(k8s.JobSets).Namespace(ns).Delete(ctx, job.Name, meta.DeleteOptions{}); err != nil {
			t.Fatal(err)
		}
		other.SetUID("replacement")
		if _, err := dyn.Resource(k8s.JobSets).Namespace(ns).Create(ctx, other, meta.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
		request(t, "GET", path+"&uid="+job.UID, 200, "archived diagnostic")
		request(t, "GET", "/api/v1/jobs/finished/logs?group=other&uid="+job.UID, 404, "NOT_FOUND")
		request(t, "GET", "/api/v1/jobs?history=true&group=other", 200, `"uid":"replacement"`)
		client.ClearActions()
		request(t, "GET", path, 200, "archived diagnostic")
		for _, action := range client.Actions() {
			if action.GetResource().Resource == "pods" {
				t.Fatal("archive fallback queried cross-group Pods")
			}
		}
		if err := dyn.Resource(k8s.JobSets).Namespace(ns).Delete(ctx, job.Name, meta.DeleteOptions{}); err != nil {
			t.Fatal(err)
		}
		w = request(t, "GET", path+"&uid="+job.UID, 200, "OOMKilled")
		if w.Header().Get("X-Heph-Log-Snapshot-Truncated") != "true" {
			t.Fatal("missing archived snapshot truncation header")
		}
		request(t, "GET", path+"&uid=other", 404, "NOT_FOUND")
		r := httptest.NewRequest("GET", path+"&uid="+job.UID, nil)
		r.Header.Set("Authorization", "Bearer bob-token")
		checkRequest(t, h, r, 404, "NOT_FOUND")
	})
	for _, hidden := range []*batch.Job{exportJob, importJob, child} {
		t.Run(hidden.Name, func(t *testing.T) {
			path := "/api/v1/jobs/" + hidden.Name
			for _, route := range []struct{ method, suffix string }{
				{"GET", ""}, {"GET", "/logs"}, {"GET", "/logs?format=records&pod=" + hidden.Name + "-pod"},
				{"GET", "/wait?timeout_seconds=1"}, {"DELETE", ""},
			} {
				t.Run(route.method+route.suffix, func(t *testing.T) {
					client.ClearActions()
					dyn.ClearActions()
					request(t, route.method, path+route.suffix, 404, `"code":"NOT_FOUND"`)
					for _, action := range append(client.Actions(), dyn.Actions()...) {
						if action.GetResource().Resource == "pods" || action.GetVerb() == "delete" {
							t.Errorf("hidden Job triggered %s on %s", action.GetVerb(), action.GetResource())
						}
					}
				})
			}
		})
	}
	for _, target := range []struct{ name, uid string }{{userJob.GetName(), string(userJob.GetUID())}, {set.GetName(), string(set.GetUID())}} {
		t.Run(target.name+" UID precondition", func(t *testing.T) {
			path := "/api/v1/jobs/" + target.name
			request(t, "GET", "/api/v1/jobs", 200, `"uid":"`+target.uid+`"`)
			request(t, "GET", path, 200, `"uid":"`+target.uid+`"`)
			request(t, "DELETE", path+"?uid=previous-instance", 409, "Job instance changed")
			request(t, "GET", path, 200, `"uid":"`+target.uid+`"`)
			request(t, "DELETE", path+"?uid="+target.uid, 204, "")
			request(t, "GET", path, 404, "")
		})
	}
}
