package k8s

import (
	"context"
	"fmt"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/tenant"
	apps "k8s.io/api/apps/v1"
	batch "k8s.io/api/batch/v1"
	core "k8s.io/api/core/v1"
	apie "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/fields"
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
	factory := informers.NewSharedInformerFactoryWithOptions(m.client, 0, informers.WithTransform(stripManagedFields))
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
			informer := c.dynamic.ForResource(gvr).Informer()
			if err := informer.SetTransform(stripManagedFields); err != nil {
				return err
			}
			c.resources[gvr] = informer
		}
	}
	m.workloadCache = c
	return nil
}

func stripManagedFields(obj any) (any, error) {
	metadata, err := apimeta.Accessor(obj)
	if err != nil {
		return nil, err
	}
	metadata.SetManagedFields(nil)
	return obj, nil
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
	if m.workloadCache == nil || !m.workloadCache.pods.HasSynced() {
		return m.client.CoreV1().Pods(ns).List(ctx, opts)
	}
	fieldSelector, err := fields.ParseSelector(opts.FieldSelector)
	if err != nil {
		return nil, err
	}
	for _, requirement := range fieldSelector.Requirements() {
		if requirement.Field != "status.phase" {
			return m.client.CoreV1().Pods(ns).List(ctx, opts)
		}
	}
	labelSelector, err := labels.Parse(opts.LabelSelector)
	if err != nil {
		return nil, err
	}
	var items []core.Pod
	err = cache.ListAllByNamespace(m.workloadCache.pods.GetIndexer(), ns, labelSelector, func(obj any) {
		pod := obj.(*core.Pod)
		if fieldSelector.Matches(fields.Set{"status.phase": string(pod.Status.Phase)}) {
			items = append(items, *pod.DeepCopy())
		}
	})
	return &core.PodList{Items: items}, err
}

func (m *dependencies) listDeployments(ctx context.Context, ns string, opts meta.ListOptions) (*apps.DeploymentList, error) {
	if m.workloadCache == nil || !m.workloadCache.deployments.HasSynced() {
		return m.client.AppsV1().Deployments(ns).List(ctx, opts)
	}
	items, err := cachedList(m.workloadCache.deployments, ns, opts, func(o any) apps.Deployment { return *o.(*apps.Deployment).DeepCopy() })
	return &apps.DeploymentList{Items: items}, err
}

func (m *dependencies) listReplicaSets(ctx context.Context, ns string, opts meta.ListOptions) (*apps.ReplicaSetList, error) {
	if m.workloadCache == nil || !m.workloadCache.replicas.HasSynced() {
		return m.client.AppsV1().ReplicaSets(ns).List(ctx, opts)
	}
	items, err := cachedList(m.workloadCache.replicas, ns, opts, func(o any) apps.ReplicaSet { return *o.(*apps.ReplicaSet).DeepCopy() })
	return &apps.ReplicaSetList{Items: items}, err
}

func (m *dependencies) listJobs(ctx context.Context, ns string, opts meta.ListOptions) (*batch.JobList, error) {
	if m.workloadCache == nil || !m.workloadCache.jobs.HasSynced() {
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
	if !informer.HasSynced() {
		return m.dynamic.Resource(gvr).Namespace(ns).List(ctx, opts)
	}
	items, err := cachedList(informer, ns, opts, func(o any) unstructured.Unstructured { return *o.(*unstructured.Unstructured).DeepCopy() })
	return &unstructured.UnstructuredList{Items: items}, err
}

// getDynamic reads one unstructured object from its registered informer once the cache has
// synced, and falls back to the API for an unregistered resource or a still-warming cache.
func (m *dependencies) getDynamic(ctx context.Context, gvr schema.GroupVersionResource, ns, name string) (*unstructured.Unstructured, error) {
	if m.workloadCache != nil {
		if informer := m.workloadCache.resources[gvr]; informer != nil && informer.HasSynced() {
			return cachedGet(informer, ns, name, gvr.GroupResource(),
				func(o any) *unstructured.Unstructured { return o.(*unstructured.Unstructured).DeepCopy() })
		}
	}
	return m.dynamic.Resource(gvr).Namespace(ns).Get(ctx, name, meta.GetOptions{})
}

func cachedGet[T any](informer cache.SharedIndexInformer, ns, name string, resource schema.GroupResource, copyObject func(any) T) (T, error) {
	var zero T
	obj, exists, err := informer.GetIndexer().GetByKey(ns + "/" + name)
	if err != nil {
		return zero, err
	}
	if !exists {
		return zero, apie.NewNotFound(resource, name)
	}
	// Copy cached values because callers may mutate nested maps or slices.
	return copyObject(obj), nil
}
