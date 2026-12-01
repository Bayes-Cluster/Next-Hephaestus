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
		if err := m.checkVolumeQuota(ctx, ns, name, size); err != nil {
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

func (m *Storage) checkVolumeQuota(ctx context.Context, ns, replacing string, requested resource.Quantity) error {
	limit, maxCount := m.cfg.Tenant.StorageLimits(config.Governance(ctx))
	total := requested.DeepCopy()
	claims, err := m.client.CoreV1().PersistentVolumeClaims(ns).List(ctx, meta.ListOptions{LabelSelector: userVolumeSelector})
	if err != nil {
		return err
	}
	count := 1
	if m.cfg.StoragePool.SharedStorageClass != "" {
		private, err := m.client.CoreV1().PersistentVolumeClaims(ns).Get(ctx, tenant.PrivateArtifacts, meta.GetOptions{})
		if err != nil {
			return err
		}
		count++
		total.Add(*private.Spec.Resources.Requests.Storage())
	}
	for _, claim := range claims.Items {
		if claim.Name != replacing {
			count++
			total.Add(*claim.Spec.Resources.Requests.Storage())
		}
	}
	if count > maxCount || total.Cmp(limit) > 0 {
		return api.Error{Code: "QUOTA_EXCEEDED", Message: fmt.Sprintf("tenant volume quota exceeded (maximum %d volumes and %s total storage)", maxCount, limit.String())}
	}
	return nil
}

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
	if refs := uses[name]; len(refs) > 0 {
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
	return api.VolumeInfo{Name: claim.Name, StorageClass: ptr.Deref(claim.Spec.StorageClassName, ""),
		AccessMode: accessMode, Size: claim.Spec.Resources.Requests.Storage().String(), Phase: phase,
		CreatedAt: claim.CreationTimestamp.Time, MountedBy: []api.VolumeUse{}}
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
	// Deletion needs to see workloads submitted before acquiring the storage lock.
	devpods, err := m.client.AppsV1().Deployments(ns).List(ctx, meta.ListOptions{LabelSelector: devSelector.String()})
	if err != nil {
		return nil, err
	}
	for _, d := range devpods.Items {
		recordPod(d.Spec.Template.Spec.Volumes, api.VolumeUse{Kind: api.KindDevPod, Name: d.Name})
	}
	jobs, err := m.client.BatchV1().Jobs(ns).List(ctx, meta.ListOptions{})
	if err != nil {
		return nil, err
	}
	for i := range jobs.Items {
		job := &jobs.Items[i]
		if jobSetChild(job) {
			continue
		}
		if status := describeJob(job).status; status != "Succeeded" && status != "Failed" {
			recordPod(job.Spec.Template.Spec.Volumes, api.VolumeUse{Kind: api.KindJob, Name: job.Name})
		}
	}
	if m.dynamic != nil {
		sets, err := m.dynamic.Resource(JobSets).Namespace(ns).List(ctx, meta.ListOptions{})
		if err != nil && !apie.IsNotFound(err) {
			return nil, err
		}
		if err == nil {
			for i := range sets.Items {
				job := &sets.Items[i]
				if status := describeJobSet(job).status; status == "Succeeded" || status == "Failed" {
					continue
				}
				replicas, _, _ := unstructured.NestedSlice(job.Object, "spec", "replicatedJobs")
				for _, raw := range replicas {
					if replica, ok := raw.(map[string]any); ok {
						recordRaw(replica, api.VolumeUse{Kind: api.KindJobSet, Name: job.GetName()}, "template", "spec", "template", "spec", "volumes")
					}
				}
			}
		}
		workflows, err := m.dynamic.Resource(Workflows).Namespace(ns).List(ctx, meta.ListOptions{})
		if err != nil && !apie.IsNotFound(err) {
			return nil, err
		}
		if err == nil {
			for _, wf := range workflows.Items {
				phase, _, _ := unstructured.NestedString(wf.Object, "status", "phase")
				if phase != "Succeeded" && phase != "Failed" && phase != "Error" {
					recordRaw(wf.Object, api.VolumeUse{Kind: api.KindWorkflow, Name: wf.GetName()}, "spec", "volumes")
				}
			}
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
