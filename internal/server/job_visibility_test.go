package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http/httptest"
	"slices"
	"testing"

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
	cfg.Auth.DevStaticTokens = map[string]string{"alice-token": "alice"}
	verifier, err := auth.NewStaticVerifier(cfg.Auth)
	if err != nil {
		t.Fatal(err)
	}
	db := phase4Store(t)
	joinGroup(t, db, "alice", group)
	job := func(name string, labels map[string]string) *batch.Job {
		return &batch.Job{ObjectMeta: meta.ObjectMeta{Name: name, Namespace: ns, UID: types.UID(name), Labels: labels},
			Status: batch.JobStatus{Active: 1}}
	}
	userLabels := map[string]string{"next-hephaestus.io/flavor": "cpu-small"}
	userJob := job("train", userLabels)
	finished := job("finished", userLabels)
	finished.Status = batch.JobStatus{Conditions: []batch.JobCondition{{Type: batch.JobComplete, Status: core.ConditionTrue}}}
	exportJob := job("heph-export-fixture-1", nil)
	importJob := job("artifact-import-fixture", map[string]string{"kueue.x-k8s.io/queue-name": config.QueueName(group)})
	child := job("distributed-worker-0", userLabels)
	child.OwnerReferences = []meta.OwnerReference{{APIVersion: "jobset.x-k8s.io/v1alpha2", Kind: "JobSet", Name: "distributed", UID: "distributed", Controller: ptr.To(true)}}
	pod := func(j *batch.Job) *core.Pod {
		return &core.Pod{ObjectMeta: meta.ObjectMeta{Name: j.Name + "-pod", Namespace: ns,
			OwnerReferences: []meta.OwnerReference{{APIVersion: "batch/v1", Kind: "Job", Name: j.Name, UID: j.UID, Controller: ptr.To(true)}}},
			Status: core.PodStatus{Phase: core.PodRunning}}
	}
	worker := pod(child)
	worker.Labels = map[string]string{"jobset.sigs.k8s.io/jobset-name": "distributed"}
	client := fake.NewSimpleClientset(userJob, finished, exportJob, importJob, child, pod(exportJob), pod(importJob), worker)
	resource := func(version, kind, namespace, name string) *unstructured.Unstructured {
		obj := &unstructured.Unstructured{Object: map[string]any{"apiVersion": version, "kind": kind}}
		obj.SetName(name)
		obj.SetNamespace(namespace)
		return obj
	}
	set := resource("jobset.x-k8s.io/v1alpha2", "JobSet", ns, "distributed")
	set.SetUID("distributed-uid")
	cluster := resource(cfg.Tenant.KueueAPIVersion, "ClusterQueue", "", cfg.Tenant.DefaultClusterQueue)
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		k8s.JobSets: "JobSetList", k8s.Workflows: "WorkflowList", tenant.KueueResource(cfg.Tenant.KueueAPIVersion, "workloads"): "WorkloadList",
	}, set, cluster, localQueue(cfg.Tenant.KueueAPIVersion, ns, group, cfg.Tenant.DefaultClusterQueue))
	logs := logSource(func(_ context.Context, _ string, pod string, _ core.PodLogOptions) (io.ReadCloser, error) {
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
			if j.Name == "distributed" && (j.Kind != api.KindJobSet || j.Status != "Running" || len(j.Pods) != 1 || j.Pods[0].Name != worker.Name) {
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
	request(t, "GET", "/api/v1/jobs/finished/wait?timeout_seconds=1", 200, "Succeeded")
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
	for _, target := range []struct{ name, uid string }{{userJob.Name, string(userJob.UID)}, {set.GetName(), string(set.GetUID())}} {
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
