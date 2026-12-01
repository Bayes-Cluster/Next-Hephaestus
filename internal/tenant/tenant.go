package tenant

import (
	"context"
	"crypto/sha256"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/auth"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/store"
	core "k8s.io/api/core/v1"
	apie "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/util/retry"
	"k8s.io/utils/ptr"
)

const TenantLabel = "next-hephaestus.io/tenant"
const VolumeManagerLabel = "hephaestus.dev/managed-by"
const UserVolume = "user-volume"

type Reconciler struct {
	client  kubernetes.Interface
	dynamic dynamic.Interface
	cfg     *config.Config
	db      *store.Store
}

func New(client kubernetes.Interface, dynamic dynamic.Interface, cfg *config.Config, stores ...*store.Store) *Reconciler {
	r := &Reconciler{client: client, dynamic: dynamic, cfg: cfg}
	if len(stores) != 0 {
		r.db = stores[0]
	}
	return r
}

func KueueResource(version, resource string) schema.GroupVersionResource {
	group, v, _ := strings.Cut(version, "/")
	return schema.GroupVersionResource{Group: group, Version: v, Resource: resource}
}

type objects[T any] interface {
	Get(context.Context, string, meta.GetOptions) (T, error)
	Create(context.Context, T, meta.CreateOptions) (T, error)
}

func ensure[T any](ctx context.Context, client objects[T], name string, desired T) (T, error) {
	current, err := client.Get(ctx, name, meta.GetOptions{})
	if !apie.IsNotFound(err) {
		return current, err
	}
	current, err = client.Create(ctx, desired, meta.CreateOptions{})
	if apie.IsAlreadyExists(err) {
		return client.Get(ctx, name, meta.GetOptions{})
	}
	return current, err
}

func (r *Reconciler) EnsureTenant(ctx context.Context, username string, groups []string) (string, error) {
	username, err := auth.SanitizeUsername(username)
	ns := "u-" + username
	if err != nil || !config.IsLabel(ns) {
		return "", fmt.Errorf("invalid tenant username")
	}
	labels := map[string]string{TenantLabel: username}
	namespace, err := ensure(ctx, r.client.CoreV1().Namespaces(), ns, &core.Namespace{ObjectMeta: meta.ObjectMeta{Name: ns, Labels: labels}})
	if err != nil {
		return "", err
	}
	if namespace.Labels[TenantLabel] != username || namespace.DeletionTimestamp != nil {
		return "", fmt.Errorf("namespace %q is not available for this tenant", ns)
	}

	t := r.cfg.Tenant
	if err := r.ensureNetworkPolicy(ctx, ns); err != nil {
		return "", err
	}
	cluster, cohort, matched := t.QueueForGroups(groups)
	governance := config.Governance(ctx)
	if governance.ClusterQueue != "" {
		cluster, matched = governance.ClusterQueue, true
	}
	if governance.Cohort != "" {
		cohort, matched = governance.Cohort, true
	}
	if cohort != "" {
		cq, err := r.dynamic.Resource(KueueResource(t.KueueAPIVersion, "clusterqueues")).Get(ctx, cluster, meta.GetOptions{})
		if err != nil {
			return "", err
		}
		if Cohort(cq) != cohort {
			return "", fmt.Errorf("ClusterQueue %q is outside configured cohort %q", cluster, cohort)
		}
	}
	queues := map[string]string{t.DefaultLocalQueue: cluster}
	for _, f := range r.cfg.Flavors {
		if f.LocalQueue == t.DefaultLocalQueue {
			continue
		}
		target := cluster
		if configured := t.LocalQueues[f.LocalQueue]; !matched && configured != "" {
			target = configured
		}
		queues[f.LocalQueue] = target
	}
	for local, cluster := range queues {
		desired := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": t.KueueAPIVersion, "kind": "LocalQueue",
			"metadata": map[string]any{"name": local, "namespace": ns},
			"spec":     map[string]any{"clusterQueue": cluster},
		}}
		client := r.dynamic.Resource(KueueResource(t.KueueAPIVersion, "localqueues")).Namespace(ns)
		queue, err := client.Get(ctx, local, meta.GetOptions{})
		if apie.IsNotFound(err) {
			queue, err = client.Create(ctx, desired, meta.CreateOptions{})
			if apie.IsAlreadyExists(err) {
				queue, err = client.Get(ctx, local, meta.GetOptions{})
			}
		}
		if err != nil {
			return "", err
		}
		target, _, _ := unstructured.NestedString(queue.Object, "spec", "clusterQueue")
		if target != cluster && (governance.ClusterQueue != "" || governance.Cohort != "") && queue.GetDeletionTimestamp() == nil {
			if err := unstructured.SetNestedField(queue.Object, cluster, "spec", "clusterQueue"); err != nil {
				return "", err
			}
			if _, err := client.Update(ctx, queue, meta.UpdateOptions{}); err != nil {
				return "", err
			}
			target = cluster
		}
		if target != cluster || queue.GetDeletionTimestamp() != nil {
			return "", fmt.Errorf("LocalQueue %s/%s does not match configured ClusterQueue", ns, local)
		}
	}
	ws := t.Workspace
	datasets := r.cfg.TenantDatasets(ctx, groups)
	if err := r.ensureStorageQuota(ctx, ns, ws, datasets); err != nil {
		return "", err
	}
	if err := r.ensureClaim(ctx, ns, ws.Name, ws.StorageClass, ws.Size, core.PersistentVolumeAccessMode(ws.AccessMode), ws.CSI, labels); err != nil {
		return "", err
	}
	if err := r.ensureArtifactClaims(ctx, ns, labels); err != nil {
		return "", err
	}
	for _, d := range datasets {
		if d.CSI == nil && d.StorageClass == "" {
			claim, err := r.client.CoreV1().PersistentVolumeClaims(ns).Get(ctx, d.PVCName, meta.GetOptions{})
			if err != nil {
				return "", err
			}
			if claim.DeletionTimestamp != nil || claim.Labels[VolumeManagerLabel] == UserVolume || !slices.Contains(claim.Spec.AccessModes, core.ReadOnlyMany) ||
				ptr.Deref(claim.Spec.VolumeMode, core.PersistentVolumeFilesystem) != core.PersistentVolumeFilesystem {
				return "", fmt.Errorf("dataset claim %s/%s must have ReadOnlyMany access", ns, d.PVCName)
			}
			continue
		}
		if err := r.ensureClaim(ctx, ns, d.PVCName, d.StorageClass, datasetSize(d), core.ReadOnlyMany, d.CSI, labels); err != nil {
			return "", err
		}
	}
	return ns, nil
}

func Cohort(queue *unstructured.Unstructured) string {
	cohort, found, _ := unstructured.NestedString(queue.Object, "spec", "cohortName")
	if !found {
		cohort, _, _ = unstructured.NestedString(queue.Object, "spec", "cohort")
	}
	return cohort
}

func (r *Reconciler) ensureClaim(ctx context.Context, ns, name, class, size string, mode core.PersistentVolumeAccessMode, static *config.StaticCSI, labels map[string]string) error {
	quantity, err := resource.ParseQuantity(size)
	if err != nil {
		return err
	}
	access := []core.PersistentVolumeAccessMode{mode}
	filesystem := core.PersistentVolumeFilesystem
	spec := core.PersistentVolumeClaimSpec{
		AccessModes: access, StorageClassName: &class, VolumeMode: &filesystem,
		Resources: core.VolumeResourceRequirements{Requests: core.ResourceList{core.ResourceStorage: quantity}},
	}
	claims := r.client.CoreV1().PersistentVolumeClaims(ns)
	current, err := claims.Get(ctx, name, meta.GetOptions{})
	if err != nil && !apie.IsNotFound(err) {
		return err
	}
	if err == nil && current.Status.Phase == core.ClaimBound {
		return r.reconcileBoundClaim(ctx, ns, name, mode, quantity)
	}
	var volume *core.PersistentVolume
	if static != nil {
		// Hash the namespace and claim pair to fit Kubernetes name limits.
		volumeName := staticVolumeName(ns, name)
		spec.VolumeName = volumeName
		expand := strings.NewReplacer("{namespace}", ns, "{name}", name).Replace
		handle := expand(static.VolumeHandle)
		if handle == "" {
			handle = volumeName
		}
		csi := &core.CSIPersistentVolumeSource{Driver: static.Driver, VolumeHandle: handle, FSType: static.FSType,
			ReadOnly: mode == core.ReadOnlyMany, VolumeAttributes: map[string]string{}}
		for key, value := range static.Attributes {
			csi.VolumeAttributes[key] = expand(value)
		}
		if len(csi.VolumeAttributes) == 0 {
			csi.VolumeAttributes = nil
		}
		if static.SecretName != "" {
			csi.NodePublishSecretRef = &core.SecretReference{Name: static.SecretName, Namespace: static.SecretNamespace}
		}
		mountOptions := make([]string, 0, len(static.MountOptions))
		for _, option := range static.MountOptions {
			mountOptions = append(mountOptions, expand(option))
		}
		desired := &core.PersistentVolume{ObjectMeta: meta.ObjectMeta{Name: volumeName, Labels: labels}, Spec: core.PersistentVolumeSpec{
			Capacity: core.ResourceList{core.ResourceStorage: quantity}, AccessModes: access, VolumeMode: &filesystem,
			ClaimRef:                      &core.ObjectReference{Namespace: ns, Name: name},
			PersistentVolumeReclaimPolicy: core.PersistentVolumeReclaimRetain, StorageClassName: class,
			MountOptions: mountOptions, PersistentVolumeSource: core.PersistentVolumeSource{CSI: csi},
		}}
		volume, err = ensure(ctx, r.client.CoreV1().PersistentVolumes(), volumeName, desired)
		if err != nil {
			return err
		}
		existing := volume.Spec
		if volume.DeletionTimestamp != nil || volume.Labels[TenantLabel] != labels[TenantLabel] || existing.ClaimRef == nil || existing.ClaimRef.Namespace != ns || existing.ClaimRef.Name != name ||
			existing.StorageClassName != class || existing.PersistentVolumeReclaimPolicy != core.PersistentVolumeReclaimRetain ||
			existing.Capacity.Storage().Cmp(quantity) < 0 || !slices.Equal(existing.AccessModes, access) ||
			(existing.VolumeMode != nil && *existing.VolumeMode != filesystem) ||
			!slices.Equal(existing.MountOptions, desired.Spec.MountOptions) || !reflect.DeepEqual(existing.CSI, csi) {
			return fmt.Errorf("persistent volume %q does not match the tenant storage configuration", volumeName)
		}
	}
	claim, err := ensure(ctx, claims, name, &core.PersistentVolumeClaim{ObjectMeta: meta.ObjectMeta{Name: name, Namespace: ns, Labels: labels}, Spec: spec})
	if err != nil {
		return err
	}
	if claim.Status.Phase == core.ClaimBound {
		return r.reconcileBoundClaim(ctx, ns, name, mode, quantity)
	}
	if claim.DeletionTimestamp != nil || claim.Labels[VolumeManagerLabel] == UserVolume || claim.Spec.StorageClassName == nil || *claim.Spec.StorageClassName != class ||
		(claim.Spec.VolumeMode != nil && *claim.Spec.VolumeMode != filesystem) ||
		!slices.Equal(claim.Spec.AccessModes, access) || claim.Spec.Resources.Requests.Storage().Cmp(quantity) < 0 ||
		(volume != nil && (claim.Spec.VolumeName != spec.VolumeName || (volume.Spec.ClaimRef.UID != "" && volume.Spec.ClaimRef.UID != claim.UID))) {
		return fmt.Errorf("persistent volume claim %s/%s does not match the tenant storage configuration", ns, name)
	}
	return nil
}

func (r *Reconciler) reconcileBoundClaim(ctx context.Context, ns, name string, mode core.PersistentVolumeAccessMode, size resource.Quantity) error {
	client := r.client.CoreV1().PersistentVolumeClaims(ns)
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		claim, err := client.Get(ctx, name, meta.GetOptions{})
		if err != nil {
			return err
		}
		if claim.DeletionTimestamp != nil || claim.Status.Phase != core.ClaimBound || claim.Labels[VolumeManagerLabel] == UserVolume ||
			ptr.Deref(claim.Spec.VolumeMode, core.PersistentVolumeFilesystem) != core.PersistentVolumeFilesystem ||
			mode == core.ReadOnlyMany && !slices.Contains(claim.Spec.AccessModes, core.ReadOnlyMany) {
			return fmt.Errorf("persistent volume claim %s/%s is unavailable for managed storage", ns, name)
		}
		class := ptr.Deref(claim.Spec.StorageClassName, "")
		if claim.Spec.Resources.Requests.Storage().Cmp(size) >= 0 || class == "" {
			return nil
		}
		sc, err := r.client.StorageV1().StorageClasses().Get(ctx, class, meta.GetOptions{})
		if apie.IsNotFound(err) {
			return nil
		}
		if err != nil || !ptr.Deref(sc.AllowVolumeExpansion, false) {
			return err
		}
		claim.Spec.Resources.Requests[core.ResourceStorage] = size
		_, err = client.Update(ctx, claim, meta.UpdateOptions{})
		return err
	})
}

func staticVolumeName(ns, name string) string {
	sum := sha256.Sum256([]byte(ns + "/" + name))
	return fmt.Sprintf("heph-%x", sum[:20])
}
