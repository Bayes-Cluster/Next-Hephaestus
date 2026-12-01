package k8s

import (
	"context"
	"fmt"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/tenant"
	apps "k8s.io/api/apps/v1"
	batch "k8s.io/api/batch/v1"
	core "k8s.io/api/core/v1"
	apie "k8s.io/apimachinery/pkg/api/errors"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic/dynamicinformer"
	"k8s.io/client-go/informers"
	"k8s.io/client-go/tools/cache"
)

type workloadCache struct {
	typed                             informers.SharedInformerFactory
	dynamic                           dynamicinformer.DynamicSharedInformerFactory
	pods, deployments, replicas, jobs cache.SharedIndexInformer
	resources                         map[schema.GroupVersionResource]cache.SharedIndexInformer
}

// ConfigureWorkloadCache registers informers before serving requests.
func (m *Observer) ConfigureWorkloadCache(ctx context.Context) error {
	factory := informers.NewSharedInformerFactory(m.client, 0)
	c := &workloadCache{
		typed:       factory,
		pods:        factory.Core().V1().Pods().Informer(),
		deployments: factory.Apps().V1().Deployments().Informer(),
		replicas:    factory.Apps().V1().ReplicaSets().Informer(),
		jobs:        factory.Batch().V1().Jobs().Informer(),
		resources:   make(map[schema.GroupVersionResource]cache.SharedIndexInformer),
	}
	if m.dynamic != nil {
		c.dynamic = dynamicinformer.NewDynamicSharedInformerFactory(m.dynamic, 0)
		for _, gvr := range []schema.GroupVersionResource{JobSets, Workflows, m.workloadResource()} {
			_, err := m.dynamic.Resource(gvr).List(ctx, meta.ListOptions{Limit: 1})
			if apie.IsNotFound(err) {
				continue
			}
			if err != nil {
				return fmt.Errorf("check API for %s: %w", gvr, err)
			}
			c.resources[gvr] = c.dynamic.ForResource(gvr).Informer()
		}
	}
	m.workloadCache = c
	return nil
}

func (m *Observer) StartWorkloadCache(ctx context.Context) {
	c := m.workloadCache
	c.typed.Start(ctx.Done())
	if c.dynamic != nil {
		c.dynamic.Start(ctx.Done())
	}
}

func (m *dependencies) workloadResource() schema.GroupVersionResource {
	return tenant.KueueResource(m.cfg.Tenant.KueueAPIVersion, "workloads")
}

// Copy cached values because callers may mutate nested slices or maps.
func cachedList[T any](informer cache.SharedIndexInformer, ns string, opts meta.ListOptions, copyObject func(any) T) ([]T, error) {
	if !informer.HasSynced() {
		return nil, apie.NewServiceUnavailable("workload cache is synchronizing")
	}
	selector, err := labels.Parse(opts.LabelSelector)
	if err != nil {
		return nil, err
	}
	var items []T
	err = cache.ListAllByNamespace(informer.GetIndexer(), ns, selector, func(obj any) {
		items = append(items, copyObject(obj))
	})
	return items, err
}

func (m *dependencies) listPods(ctx context.Context, ns string, opts meta.ListOptions) (*core.PodList, error) {
	if m.workloadCache == nil {
		return m.client.CoreV1().Pods(ns).List(ctx, opts)
	}
	items, err := cachedList(m.workloadCache.pods, ns, opts, func(o any) core.Pod { return *o.(*core.Pod).DeepCopy() })
	return &core.PodList{Items: items}, err
}

func (m *dependencies) listDeployments(ctx context.Context, ns string, opts meta.ListOptions) (*apps.DeploymentList, error) {
	if m.workloadCache == nil {
		return m.client.AppsV1().Deployments(ns).List(ctx, opts)
	}
	items, err := cachedList(m.workloadCache.deployments, ns, opts, func(o any) apps.Deployment { return *o.(*apps.Deployment).DeepCopy() })
	return &apps.DeploymentList{Items: items}, err
}

func (m *dependencies) listReplicaSets(ctx context.Context, ns string, opts meta.ListOptions) (*apps.ReplicaSetList, error) {
	if m.workloadCache == nil {
		return m.client.AppsV1().ReplicaSets(ns).List(ctx, opts)
	}
	items, err := cachedList(m.workloadCache.replicas, ns, opts, func(o any) apps.ReplicaSet { return *o.(*apps.ReplicaSet).DeepCopy() })
	return &apps.ReplicaSetList{Items: items}, err
}

func (m *dependencies) listJobs(ctx context.Context, ns string, opts meta.ListOptions) (*batch.JobList, error) {
	if m.workloadCache == nil {
		return m.client.BatchV1().Jobs(ns).List(ctx, opts)
	}
	items, err := cachedList(m.workloadCache.jobs, ns, opts, func(o any) batch.Job { return *o.(*batch.Job).DeepCopy() })
	return &batch.JobList{Items: items}, err
}

func (m *dependencies) listDynamic(ctx context.Context, gvr schema.GroupVersionResource, ns string, opts meta.ListOptions) (*unstructured.UnstructuredList, error) {
	if m.workloadCache == nil {
		return m.dynamic.Resource(gvr).Namespace(ns).List(ctx, opts)
	}
	informer := m.workloadCache.resources[gvr]
	if informer == nil {
		return nil, apie.NewNotFound(gvr.GroupResource(), "")
	}
	items, err := cachedList(informer, ns, opts, func(o any) unstructured.Unstructured { return *o.(*unstructured.Unstructured).DeepCopy() })
	return &unstructured.UnstructuredList{Items: items}, err
}

func cachedGet[T any](informer cache.SharedIndexInformer, ns, name string, resource schema.GroupResource) (T, error) {
	var zero T
	if !informer.HasSynced() {
		return zero, apie.NewServiceUnavailable("workload cache is synchronizing")
	}
	obj, exists, err := informer.GetIndexer().GetByKey(ns + "/" + name)
	if err != nil {
		return zero, err
	}
	if !exists {
		return zero, apie.NewNotFound(resource, name)
	}
	return obj.(T), nil
}
