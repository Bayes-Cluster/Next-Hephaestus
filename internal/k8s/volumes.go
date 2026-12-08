package k8s

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/tenant"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	"golang.org/x/sync/errgroup"
	apps "k8s.io/api/apps/v1"
	batch "k8s.io/api/batch/v1"
	core "k8s.io/api/core/v1"
	apie "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/util/retry"
	"k8s.io/utils/ptr"
)

type tenantStorageLock struct {
	sync.RWMutex
	users int
}

func (m *dependencies) lockTenantStorage(namespace string, exclusive bool) func() {
	m.storageLocksMu.Lock()
	if m.storageLocks == nil {
		m.storageLocks = make(map[string]*tenantStorageLock)
	}
	lock := m.storageLocks[namespace]
	if lock == nil {
		lock = &tenantStorageLock{}
		m.storageLocks[namespace] = lock
	}
	lock.users++
	m.storageLocksMu.Unlock()

	acquire, release := lock.RLock, lock.RUnlock
	if exclusive {
		acquire, release = lock.Lock, lock.Unlock
	}
	acquire()
	return func() {
		release()
		m.storageLocksMu.Lock()
		lock.users--
		if lock.users == 0 {
			delete(m.storageLocks, namespace)
		}
		m.storageLocksMu.Unlock()
	}
}

const userVolumeSelector = tenant.VolumeManagerLabel + "=" + tenant.UserVolume

func (m *Storage) userClaim(ctx context.Context, ns, name string) (*core.PersistentVolumeClaim, error) {
	if !config.IsName(name) {
		return nil, invalid("invalid volume name")
	}
	if name == m.cfg.Tenant.Workspace.Name || slices.ContainsFunc(m.cfg.Datasets, func(d config.Dataset) bool { return d.PVCName == name }) {
		return nil, apie.NewNotFound(schema.GroupResource{Resource: "volumes"}, name)
	}
	claim, err := m.client.CoreV1().PersistentVolumeClaims(ns).Get(ctx, name, meta.GetOptions{})
	if err == nil && claim.Labels[tenant.VolumeManagerLabel] != tenant.UserVolume {
		return nil, apie.NewNotFound(schema.GroupResource{Resource: "volumes"}, name)
	}
	if err == nil && claim.DeletionTimestamp != nil {
		return nil, api.Error{Code: "CONFLICT", Message: fmt.Sprintf("volume %q is being deleted", name)}
	}
	return claim, err
}

func (m *Storage) ListVolumes(ctx context.Context, ns string) ([]api.VolumeInfo, error) {
	claims, err := m.client.CoreV1().PersistentVolumeClaims(ns).List(ctx, meta.ListOptions{LabelSelector: userVolumeSelector})
	if err != nil {
		return nil, err
	}
	out := make([]api.VolumeInfo, 0, len(claims.Items))
	if len(claims.Items) == 0 {
		return out, nil
	}
	uses, err := m.volumeUses(ctx, ns)
	if err != nil {
		return nil, err
	}
	for i := range claims.Items {
		claim := &claims.Items[i]
		info := volumeInfo(claim)
		info.MountedBy = append(info.MountedBy, uses[claim.Name]...)
		out = append(out, info)
	}
	slices.SortFunc(out, func(a, b api.VolumeInfo) int { return strings.Compare(a.Name, b.Name) })
	return out, nil
}

func (m *Storage) CreateVolume(ctx context.Context, ns string, req api.CreateVolumeRequest) (api.VolumeInfo, error) {
	defer m.lockTenantStorage(ns, true)()
	if !config.IsName(req.Name) {
		return api.VolumeInfo{}, invalid("invalid volume name")
	}
	if config.ReservedArtifactPVC(req.Name) || req.Name == m.cfg.Tenant.Workspace.Name ||
		slices.ContainsFunc(m.cfg.Datasets, func(d config.Dataset) bool { return d.PVCName == req.Name }) {
		return api.VolumeInfo{}, invalid("volume name %q is reserved", req.Name)
	}
	size, err := config.StorageQuantity(req.Size)
	if err != nil {
		return api.VolumeInfo{}, invalid("invalid volume size: %s", err)
	}
	class, allowed := m.cfg.Tenant.StorageClass(req.StorageClass)
	if !allowed {
		return api.VolumeInfo{}, invalid("StorageClass %q is not allowed or no default StorageClass is configured", req.StorageClass)
	}
	if req.AccessMode == "" {
		req.AccessMode = class.AccessModes[0]
	}
	if !slices.Contains(class.AccessModes, req.AccessMode) {
		return api.VolumeInfo{}, invalid("access mode %q is not allowed for StorageClass %q", req.AccessMode, class.Name)
	}
	claims := m.client.CoreV1().PersistentVolumeClaims(ns)
	if _, err := claims.Get(ctx, req.Name, meta.GetOptions{}); !apie.IsNotFound(err) {
		if err == nil {
			err = api.Error{Code: "ALREADY_EXISTS", Message: "volume name is already in use"}
		}
		return api.VolumeInfo{}, err
	}
	if err := m.checkVolumeQuota(ctx, ns, "", size); err != nil {
		return api.VolumeInfo{}, err
	}
	claim, err := claims.Create(ctx, &core.PersistentVolumeClaim{
		ObjectMeta: meta.ObjectMeta{Name: req.Name, Namespace: ns, Labels: map[string]string{tenant.VolumeManagerLabel: tenant.UserVolume}},
		Spec: core.PersistentVolumeClaimSpec{
			StorageClassName: &class.Name, AccessModes: []core.PersistentVolumeAccessMode{core.PersistentVolumeAccessMode(req.AccessMode)},
			VolumeMode: ptr.To(core.PersistentVolumeFilesystem),
			Resources:  core.VolumeResourceRequirements{Requests: core.ResourceList{core.ResourceStorage: size}},
		},
	}, meta.CreateOptions{})
	if err != nil {
		return api.VolumeInfo{}, volumeWriteError(err)
	}
	return volumeInfo(claim), nil
}

func (m *Storage) ResizeVolume(ctx context.Context, ns, name string, req api.ResizeVolumeRequest) (api.VolumeInfo, error) {
	defer m.lockTenantStorage(ns, true)()
	size, err := config.StorageQuantity(req.Size)
	if err != nil {
		return api.VolumeInfo{}, invalid("invalid volume size: %s", err)
	}
	var out api.VolumeInfo
	err = retry.RetryOnConflict(retry.DefaultRetry, func() error {
		claim, err := m.userClaim(ctx, ns, name)
		if err != nil {
			return err
		}
		switch size.Cmp(*claim.Spec.Resources.Requests.Storage()) {
		case -1:
			return invalid("volume size cannot decrease")
		case 0:
			out = volumeInfo(claim)
			return nil
		}
		class, allowed := m.cfg.Tenant.StorageClass(ptr.Deref(claim.Spec.StorageClassName, ""))
		if claim.Spec.StorageClassName == nil || *claim.Spec.StorageClassName == "" || !allowed || !class.AllowExpansion {
			return invalid("StorageClass %q does not allow volume expansion", ptr.Deref(claim.Spec.StorageClassName, ""))
		}
		// Expanding an existing volume answers only to the storage cap: a lowered volume count
		// must not hold volumes that already exist.
		if err := m.checkVolumeCapacity(ctx, ns, name, size); err != nil {
			return err
		}
		claim.Spec.Resources.Requests[core.ResourceStorage] = size
		claim, err = m.client.CoreV1().PersistentVolumeClaims(ns).Update(ctx, claim, meta.UpdateOptions{})
		if err == nil {
			out = volumeInfo(claim)
		}
		return err
	})
	return out, volumeWriteError(err)
}

func volumeWriteError(err error) error {
	if apie.IsForbidden(err) && strings.Contains(err.Error(), "exceeded quota") {
		return api.Error{Code: "QUOTA_EXCEEDED", Message: "namespace persistent volume quota exceeded"}
	}
	if apie.IsForbidden(err) || apie.IsInvalid(err) {
		return invalid("Kubernetes rejected the volume request: %s", err)
	}
	return err
}

// checkVolumeQuota answers to both limits of a new volume: the count and the total storage.
func (m *Storage) checkVolumeQuota(ctx context.Context, ns, replacing string, requested resource.Quantity) error {
	_, maxCount := m.cfg.Tenant.StorageLimits(config.Governance(ctx))
	claims, err := m.client.CoreV1().PersistentVolumeClaims(ns).List(ctx, meta.ListOptions{LabelSelector: userVolumeSelector})
	if err != nil {
		return err
	}
	count := 1
	if m.cfg.StoragePool.SharedStorageClass != "" {
		if _, err := m.client.CoreV1().PersistentVolumeClaims(ns).Get(ctx, tenant.PrivateArtifacts, meta.GetOptions{}); err != nil {
			return err
		}
		count++
	}
	for _, claim := range claims.Items {
		if claim.Name != replacing {
			count++
		}
	}
	if count > maxCount {
		limit, _ := m.cfg.Tenant.StorageLimits(config.Governance(ctx))
		return api.Error{Code: "QUOTA_EXCEEDED", Message: fmt.Sprintf("tenant volume quota exceeded (maximum %d volumes and %s total storage)", maxCount, limit.String())}
	}
	return m.checkVolumeCapacity(ctx, ns, replacing, requested)
}

// checkVolumeCapacity answers to the total storage of the tenant's volumes alone.
func (m *Storage) checkVolumeCapacity(ctx context.Context, ns, replacing string, requested resource.Quantity) error {
	limit, _ := m.cfg.Tenant.StorageLimits(config.Governance(ctx))
	total := requested.DeepCopy()
	claims, err := m.client.CoreV1().PersistentVolumeClaims(ns).List(ctx, meta.ListOptions{LabelSelector: userVolumeSelector})
	if err != nil {
		return err
	}
	if m.cfg.StoragePool.SharedStorageClass != "" {
		private, err := m.client.CoreV1().PersistentVolumeClaims(ns).Get(ctx, tenant.PrivateArtifacts, meta.GetOptions{})
		if err != nil {
			return err
		}
		total.Add(*private.Spec.Resources.Requests.Storage())
	}
	for _, claim := range claims.Items {
		if claim.Name != replacing {
			total.Add(*claim.Spec.Resources.Requests.Storage())
		}
	}
	if total.Cmp(limit) > 0 {
		return api.Error{Code: "QUOTA_EXCEEDED", Message: fmt.Sprintf("tenant volume quota exceeded (maximum %s total storage)", limit.String())}
	}
	return nil
}

// DeleteVolume removes an unused volume. A live DevPod or job refuses first, before anything
// changes; a stopped DevPod does not block — its spec drops the volume so the next start does
// not remount a claim that is gone — and stays listed as a hint.
func (m *Storage) DeleteVolume(ctx context.Context, ns, name string) error {
	defer m.lockTenantStorage(ns, true)()
	claim, err := m.userClaim(ctx, ns, name)
	if err != nil {
		return err
	}
	uses, err := m.volumeUses(ctx, ns)
	if err != nil {
		return err
	}
	if refs := liveUses(uses[name]); len(refs) > 0 {
		return api.Error{Code: "CONFLICT", Message: fmt.Sprintf("volume %q is referenced by %s %q", name, refs[0].Kind, refs[0].Name)}
	}
	if err := m.stripStoppedDevPods(ctx, ns, name); err != nil {
		return err
	}
	// A stopped DevPod may have started while the strip ran: the refusal names it.
	uses, err = m.volumeUses(ctx, ns)
	if err != nil {
		return err
	}
	if refs := liveUses(uses[name]); len(refs) > 0 {
		return api.Error{Code: "CONFLICT", Message: fmt.Sprintf("volume %q is referenced by %s %q", name, refs[0].Kind, refs[0].Name)}
	}
	pods, err := m.client.CoreV1().Pods(ns).List(ctx, meta.ListOptions{})
	if err != nil {
		return err
	}
	for _, pod := range pods.Items {
		if pod.Status.Phase != core.PodSucceeded && pod.Status.Phase != core.PodFailed &&
			slices.ContainsFunc(pod.Spec.Volumes, func(v core.Volume) bool {
				return v.PersistentVolumeClaim != nil && v.PersistentVolumeClaim.ClaimName == name
			}) {
			return api.Error{Code: "CONFLICT", Message: fmt.Sprintf("volume %q is still referenced by pod %q", name, pod.Name)}
		}
	}
	return m.client.CoreV1().PersistentVolumeClaims(ns).Delete(ctx, name, meta.DeleteOptions{
		Preconditions: &meta.Preconditions{UID: &claim.UID, ResourceVersion: &claim.ResourceVersion},
	})
}

func liveUses(refs []api.VolumeUse) []api.VolumeUse {
	return slices.DeleteFunc(slices.Clone(refs), func(use api.VolumeUse) bool { return use.Stopped })
}

// stripStoppedDevPods drops the claim from the pod template of every stopped DevPod that mounts
// it. Each update re-reads the Deployment — start and the idle wake take no storage lock — so a
// DevPod that became live meanwhile answers the conflict that names it. Terminating and
// idle-deleted Deployments are already gone and keep their spec.
func (m *Storage) stripStoppedDevPods(ctx context.Context, ns, claimName string) error {
	deployments := m.client.AppsV1().Deployments(ns)
	devpods, err := deployments.List(ctx, meta.ListOptions{LabelSelector: devSelector.String()})
	if err != nil {
		return err
	}
	for i := range devpods.Items {
		d := &devpods.Items[i]
		if d.DeletionTimestamp != nil || devStopReason(d) == stopDeleted || ptr.Deref(d.Spec.Replicas, 1) != 0 {
			continue
		}
		stripped := d.DeepCopy()
		if !stripClaim(&stripped.Spec.Template.Spec, claimName) {
			continue
		}
		if _, err := deployments.Update(ctx, stripped, meta.UpdateOptions{}); apie.IsConflict(err) {
			return api.Error{Code: "CONFLICT", Message: fmt.Sprintf("volume %q is referenced by devpod %q", claimName, d.Name)}
		} else if err != nil {
			return volumeWriteError(err)
		}
	}
	return nil
}

// stripClaim removes a PVC volume and every mount of it from a pod template, reporting whether
// the template mounted the claim at all.
func stripClaim(spec *core.PodSpec, claimName string) bool {
	removed := map[string]bool{}
	kept := make([]core.Volume, 0, len(spec.Volumes))
	for _, volume := range spec.Volumes {
		if volume.PersistentVolumeClaim != nil && volume.PersistentVolumeClaim.ClaimName == claimName {
			removed[volume.Name] = true
			continue
		}
		kept = append(kept, volume)
	}
	if len(removed) == 0 {
		return false
	}
	spec.Volumes = kept
	for i := range spec.InitContainers {
		spec.InitContainers[i].VolumeMounts = slices.DeleteFunc(spec.InitContainers[i].VolumeMounts,
			func(mount core.VolumeMount) bool { return removed[mount.Name] })
	}
	for i := range spec.Containers {
		spec.Containers[i].VolumeMounts = slices.DeleteFunc(spec.Containers[i].VolumeMounts,
			func(mount core.VolumeMount) bool { return removed[mount.Name] })
	}
	return true
}

func volumeInfo(claim *core.PersistentVolumeClaim) api.VolumeInfo {
	phase := string(claim.Status.Phase)
	if phase == "" {
		phase = string(core.ClaimPending)
	}
	if claim.DeletionTimestamp != nil {
		phase = "Terminating"
	}
	var accessMode string
	if len(claim.Spec.AccessModes) > 0 {
		accessMode = string(claim.Spec.AccessModes[0])
	}
	// The requested size applies immediately; the bound capacity and the resize conditions tell
	// whether the filesystem has caught up yet. A condition only counts while it holds: a
	// finished or failed resize leaves a Resizing entry behind that no longer says resizing.
	resize := "none"
	for _, condition := range claim.Status.Conditions {
		if condition.Status != core.ConditionTrue {
			continue
		}
		switch condition.Type {
		case core.PersistentVolumeClaimResizing:
			resize = "resizing"
		case core.PersistentVolumeClaimFileSystemResizePending:
			resize = "filesystem_resize_pending"
		}
	}
	actual := ""
	if bound, ok := claim.Status.Capacity[core.ResourceStorage]; ok {
		actual = bound.String()
	}
	return api.VolumeInfo{Name: claim.Name, StorageClass: ptr.Deref(claim.Spec.StorageClassName, ""),
		AccessMode: accessMode, Size: claim.Spec.Resources.Requests.Storage().String(), ActualSize: actual,
		ResizeStatus: resize, Phase: phase, CreatedAt: claim.CreationTimestamp.Time, MountedBy: []api.VolumeUse{}}
}

func (m *Storage) volumeUses(ctx context.Context, ns string) (map[string][]api.VolumeUse, error) {
	uses := map[string][]api.VolumeUse{}
	record := func(claim string, use api.VolumeUse) {
		if claim != "" && !slices.Contains(uses[claim], use) {
			uses[claim] = append(uses[claim], use)
		}
	}
	recordPod := func(volumes []core.Volume, use api.VolumeUse) {
		for _, volume := range volumes {
			if volume.PersistentVolumeClaim != nil {
				record(volume.PersistentVolumeClaim.ClaimName, use)
			}
		}
	}
	recordRaw := func(obj map[string]any, use api.VolumeUse, path ...string) {
		volumes, _, _ := unstructured.NestedSlice(obj, path...)
		for _, raw := range volumes {
			if volume, ok := raw.(map[string]any); ok {
				name, _, _ := unstructured.NestedString(volume, "persistentVolumeClaim", "claimName")
				record(name, use)
			}
		}
	}
	// Deletion needs to see workloads submitted before acquiring the storage lock. Every DevPod
	// is listed; the stopped marker separates the ones that block a deletion from the hints.
	// The four List calls are independent, so they run concurrently and the results merge in
	// the original serial order.
	var devpods *apps.DeploymentList
	var jobsList *batch.JobList
	var sets, workflows *unstructured.UnstructuredList
	var setsErr, workflowsErr error
	group, gathered := errgroup.WithContext(ctx)
	group.Go(func() error {
		list, err := m.client.AppsV1().Deployments(ns).List(gathered, meta.ListOptions{LabelSelector: devSelector.String()})
		devpods = list
		return err
	})
	group.Go(func() error {
		list, err := m.client.BatchV1().Jobs(ns).List(gathered, meta.ListOptions{})
		jobsList = list
		return err
	})
	group.Go(func() error {
		if m.dynamic == nil {
			sets = &unstructured.UnstructuredList{}
			return nil
		}
		list, err := m.dynamic.Resource(JobSets).Namespace(ns).List(gathered, meta.ListOptions{})
		if apie.IsNotFound(err) {
			sets = &unstructured.UnstructuredList{}
			return nil
		}
		sets, setsErr = list, err
		return nil
	})
	group.Go(func() error {
		if m.dynamic == nil {
			workflows = &unstructured.UnstructuredList{}
			return nil
		}
		list, err := m.dynamic.Resource(Workflows).Namespace(ns).List(gathered, meta.ListOptions{})
		if apie.IsNotFound(err) {
			workflows = &unstructured.UnstructuredList{}
			return nil
		}
		workflows, workflowsErr = list, err
		return nil
	})
	if err := group.Wait(); err != nil {
		return nil, err
	}
	if setsErr != nil {
		return nil, setsErr
	}
	if workflowsErr != nil {
		return nil, workflowsErr
	}
	for i := range devpods.Items {
		d := &devpods.Items[i]
		stopped := d.DeletionTimestamp != nil || devStopReason(d) != "" || ptr.Deref(d.Spec.Replicas, 1) == 0
		recordPod(d.Spec.Template.Spec.Volumes, api.VolumeUse{Kind: api.KindDevPod, Name: d.Name, Stopped: stopped})
	}
	for i := range jobsList.Items {
		job := &jobsList.Items[i]
		if jobSetChild(job) {
			continue
		}
		if status := describeJob(job).status; status != "Succeeded" && status != "Failed" {
			recordPod(job.Spec.Template.Spec.Volumes, api.VolumeUse{Kind: api.KindJob, Name: job.Name})
		}
	}
	for i := range sets.Items {
		job := &sets.Items[i]
		if status := describeJobSet(job).status; status == "Succeeded" || status == "Failed" {
			continue
		}
		replicas, _, _ := unstructured.NestedSlice(job.Object, "spec", "replicatedJobs")
		for _, raw := range replicas {
			if replica, ok := raw.(map[string]any); ok {
				recordRaw(replica, api.VolumeUse{Kind: api.KindJob, Name: job.GetName()}, "template", "spec", "template", "spec", "volumes")
			}
		}
	}
	for _, wf := range workflows.Items {
		phase, _, _ := unstructured.NestedString(wf.Object, "status", "phase")
		if phase != "Succeeded" && phase != "Failed" && phase != "Error" {
			recordRaw(wf.Object, api.VolumeUse{Kind: api.KindWorkflow, Name: wf.GetName()}, "spec", "volumes")
		}
	}
	for _, refs := range uses {
		slices.SortFunc(refs, func(a, b api.VolumeUse) int {
			if a.Kind != b.Kind {
				return strings.Compare(a.Kind, b.Kind)
			}
			return strings.Compare(a.Name, b.Name)
		})
	}
	return uses, nil
}
