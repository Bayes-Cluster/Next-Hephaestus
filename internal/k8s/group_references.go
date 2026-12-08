package k8s

import (
	"context"
	"fmt"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/tenant"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	"golang.org/x/sync/errgroup"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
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
	queue := config.QueueName(id)
	// Every List runs concurrently; the results are then judged in the original serial
	// order, so the kind a refusal names never depends on which List answered first.
	type census struct {
		count  int
		err    error
		absent bool // a 404 on the optional JobSet and Argo collections
	}
	// Older workloads may carry only the Kueue queue label.
	selectors := []labels.Set{{groupLabel: id}, {queueLabel: queue}}
	const kinds = 5 // Job, DevPod, Pod, JobSet, Workflow
	results := make([]census, len(selectors)*kinds)
	var localQueues *unstructured.UnstructuredList
	var localQueueErr error
	var kueueWorkloads *unstructured.UnstructuredList
	var kueueWorkloadErr error
	group, gathered := errgroup.WithContext(ctx)
	for s, selector := range selectors {
		options := meta.ListOptions{LabelSelector: selector.String()}
		base := s * kinds
		group.Go(func() error {
			jobs, err := m.client.BatchV1().Jobs("").List(gathered, options)
			c := census{err: err}
			if err == nil {
				c.count = len(jobs.Items)
			}
			results[base] = c
			return nil
		})
		group.Go(func() error {
			deployments, err := m.client.AppsV1().Deployments("").List(gathered, options)
			c := census{err: err}
			if err == nil {
				c.count = len(deployments.Items)
			}
			results[base+1] = c
			return nil
		})
		group.Go(func() error {
			pods, err := m.client.CoreV1().Pods("").List(gathered, options)
			c := census{err: err}
			if err == nil {
				c.count = len(pods.Items)
			}
			results[base+2] = c
			return nil
		})
		for i, resource := range []schema.GroupVersionResource{JobSets, Workflows} {
			index := base + 3 + i
			group.Go(func() error {
				list, err := m.dynamic.Resource(resource).List(gathered, options)
				// JobSet and Argo are optional. A collection 404 means the API
				// resource is absent. Other errors leave references unverified.
				if err != nil {
					results[index] = census{err: err, absent: apierrors.IsNotFound(err)}
					return nil
				}
				results[index] = census{count: len(list.Items)}
				return nil
			})
		}
	}
	group.Go(func() error {
		localQueues, localQueueErr = m.dynamic.Resource(tenant.KueueResource(m.cfg.Tenant.KueueAPIVersion, "localqueues")).List(gathered,
			meta.ListOptions{FieldSelector: fields.OneTermEqualSelector("metadata.name", queue).String()})
		return nil
	})
	group.Go(func() error {
		kueueWorkloads, kueueWorkloadErr = m.dynamic.Resource(m.workloadResource()).List(gathered, meta.ListOptions{})
		return nil
	})
	_ = group.Wait()
	for s := range selectors {
		base := s * kinds
		for i, kind := range []string{"Job", "DevPod", "Pod"} {
			c := results[base+i]
			if c.err != nil {
				return check(kind, 0, c.err)
			}
			if err := check(kind, c.count, nil); err != nil {
				return err
			}
		}
		for i, kind := range []string{"JobSet", "Workflow"} {
			c := results[base+3+i]
			if c.absent {
				continue
			}
			if c.err != nil {
				return check(kind, 0, c.err)
			}
			if err := check(kind, c.count, nil); err != nil {
				return err
			}
		}
	}
	if localQueueErr != nil {
		return check("LocalQueue", 0, localQueueErr)
	}
	for _, item := range localQueues.Items {
		if item.GetName() != queue {
			continue
		}
		// Idle queues can stay in place because deleted group IDs are retired.
		for _, field := range []string{"pendingWorkloads", "reservingWorkloads", "admittedWorkloads"} {
			count, _, err := unstructured.NestedInt64(item.Object, "status", field)
			if err != nil || count < 0 {
				return check("LocalQueue", 0, fmt.Errorf("%s/%s has invalid %s", item.GetNamespace(), queue, field))
			}
			if count > 0 {
				return api.Error{Code: "CONFLICT", Message: fmt.Sprintf("LocalQueue %s/%s has %s=%d", item.GetNamespace(), queue, field, count)}
			}
		}
	}
	if kueueWorkloadErr != nil {
		return check("Kueue Workload", 0, kueueWorkloadErr)
	}
	for _, item := range kueueWorkloads.Items {
		name, _, err := unstructured.NestedString(item.Object, "spec", "queueName")
		if err != nil || name == queue {
			return check("Kueue Workload", 1, err)
		}
	}
	return nil
}
