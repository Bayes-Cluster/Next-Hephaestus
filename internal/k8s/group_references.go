package k8s

import (
	"context"
	"fmt"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/tenant"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// CheckGroupReferences reads from the API server so a recently accepted workload
// cannot be missed by the informer cache. Retained workload objects also block deletion.
func (m *Observer) CheckGroupReferences(ctx context.Context, id string) error {
	check := func(kind string, count int, err error) error {
		if err != nil {
			return api.Error{Code: "UNAVAILABLE", Message: fmt.Sprintf("cannot check group %s references: %v", kind, err)}
		}
		if count != 0 {
			return api.Error{Code: "CONFLICT", Message: fmt.Sprintf("group has Kubernetes %s references", kind)}
		}
		return nil
	}
	if m.client == nil || m.dynamic == nil {
		return api.Error{Code: "UNAVAILABLE", Message: "group workloads cannot be checked"}
	}
	options := meta.ListOptions{LabelSelector: labels.Set{groupLabel: id}.String()}
	jobs, err := m.client.BatchV1().Jobs("").List(ctx, options)
	if err != nil {
		return check("Job", 0, err)
	}
	if err := check("Job", len(jobs.Items), nil); err != nil {
		return err
	}
	deployments, err := m.client.AppsV1().Deployments("").List(ctx, options)
	if err != nil {
		return check("DevPod", 0, err)
	}
	if err := check("DevPod", len(deployments.Items), nil); err != nil {
		return err
	}
	pods, err := m.client.CoreV1().Pods("").List(ctx, options)
	if err != nil {
		return check("Pod", 0, err)
	}
	if err := check("Pod", len(pods.Items), nil); err != nil {
		return err
	}
	for _, resource := range []struct {
		kind string
		gvr  schema.GroupVersionResource
	}{{"JobSet", JobSets}, {"Workflow", Workflows}} {
		list, err := m.dynamic.Resource(resource.gvr).List(ctx, options)
		if err != nil {
			return check(resource.kind, 0, err)
		}
		if err := check(resource.kind, len(list.Items), nil); err != nil {
			return err
		}
	}
	queue := config.QueueName(id)
	queues, err := m.dynamic.Resource(tenant.KueueResource(m.cfg.Tenant.KueueAPIVersion, "localqueues")).List(ctx,
		meta.ListOptions{FieldSelector: fields.OneTermEqualSelector("metadata.name", queue).String()})
	if err != nil {
		return check("LocalQueue", 0, err)
	}
	for _, item := range queues.Items {
		if item.GetName() == queue {
			return check("LocalQueue", 1, nil)
		}
	}
	workloads, err := m.dynamic.Resource(m.workloadResource()).List(ctx, meta.ListOptions{})
	if err != nil {
		return check("Kueue Workload", 0, err)
	}
	for _, item := range workloads.Items {
		name, _, err := unstructured.NestedString(item.Object, "spec", "queueName")
		if err != nil || name == queue {
			return check("Kueue Workload", 1, err)
		}
	}
	return nil
}
