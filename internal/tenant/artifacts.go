package tenant

import (
	"context"
	"fmt"
	"reflect"
	"slices"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	core "k8s.io/api/core/v1"
	apie "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
)

var ArtifactNamespace = config.PlatformNamespace()

const (
	PrivateArtifacts  = config.PrivateArtifactsPVC
	PublicArtifacts   = "public-artifacts-pvc"
	PublicArtifactsRO = config.PublicArtifactsReadOnlyPVC
	publicPoolSize    = "100Gi"
)

func (r *Reconciler) ensureArtifactClaims(ctx context.Context, ns string, labels map[string]string) error {
	pool := r.cfg.StoragePool
	if pool.SharedStorageClass == "" {
		return nil
	}
	if err := r.ensureClaim(ctx, ns, PrivateArtifacts, pool.SharedStorageClass, pool.PrivateSize(), core.ReadWriteMany, nil, labels); err != nil {
		return err
	}
	if err := r.ensureClaim(ctx, ArtifactNamespace, PublicArtifacts, pool.SharedStorageClass, publicPoolSize, core.ReadWriteMany, nil, nil); err != nil {
		return err
	}
	_, err := r.EnsureArtifactAlias(ctx, ArtifactNamespace, PublicArtifacts, ns, PublicArtifactsRO, resource.MustParse(publicPoolSize))
	return err
}

// EnsureArtifactAlias prebinds a distinct claim to the same filesystem. The
// driver must support read-only access to the existing shared volume handle.
func (r *Reconciler) EnsureArtifactAlias(ctx context.Context, sourceNS, sourceName, destNS, destName string, size resource.Quantity) (bool, error) {
	lookup := r.client.CoreV1().PersistentVolumeClaims(sourceNS)
	source, err := lookup.Get(ctx, sourceName, meta.GetOptions{})
	if apie.IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if source.Status.Phase != core.ClaimBound || source.Spec.VolumeName == "" {
		return false, nil
	}
	if source.DeletionTimestamp != nil || !slices.Contains(source.Spec.AccessModes, core.ReadWriteMany) {
		return false, fmt.Errorf("artifact source claim %s/%s must support ReadWriteMany", sourceNS, sourceName)
	}
	pvs := r.client.CoreV1().PersistentVolumes()
	backing, err := pvs.Get(ctx, source.Spec.VolumeName, meta.GetOptions{})
	if err != nil {
		return false, err
	}
	pvSource := core.PersistentVolumeSource{}
	switch {
	case backing.Spec.CSI != nil:
		pvSource.CSI = backing.Spec.CSI.DeepCopy()
		pvSource.CSI.ReadOnly = true
		pvSource.CSI.ControllerExpandSecretRef = nil
	case backing.Spec.NFS != nil:
		pvSource.NFS = backing.Spec.NFS.DeepCopy()
		pvSource.NFS.ReadOnly = true
	default:
		return false, fmt.Errorf("artifact volume %s must use a shared CSI or NFS filesystem", backing.Name)
	}
	pvName := staticVolumeName(destNS, destName)
	access := []core.PersistentVolumeAccessMode{core.ReadOnlyMany}
	mode := core.PersistentVolumeFilesystem
	want := &core.PersistentVolume{ObjectMeta: meta.ObjectMeta{Name: pvName}, Spec: core.PersistentVolumeSpec{
		Capacity: core.ResourceList{core.ResourceStorage: size}, AccessModes: access, VolumeMode: &mode,
		ClaimRef: &core.ObjectReference{Namespace: destNS, Name: destName}, PersistentVolumeSource: pvSource,
		PersistentVolumeReclaimPolicy: core.PersistentVolumeReclaimRetain,
		MountOptions:                  backing.Spec.MountOptions, NodeAffinity: backing.Spec.NodeAffinity,
	}}
	pv, err := ensure(ctx, pvs, pvName, want)
	if err != nil {
		return false, err
	}
	actualSource := pv.Spec.PersistentVolumeSource
	if actualSource.CSI != nil && actualSource.CSI.ControllerExpandSecretRef != nil {
		// A read-only alias does not expand the backing volume.
		actualSource.CSI = actualSource.CSI.DeepCopy()
		actualSource.CSI.ControllerExpandSecretRef = nil
	}
	if pv.DeletionTimestamp != nil || pv.Spec.ClaimRef == nil || pv.Spec.ClaimRef.Namespace != destNS || pv.Spec.ClaimRef.Name != destName ||
		!reflect.DeepEqual(actualSource, pvSource) || !slices.Equal(pv.Spec.AccessModes, access) ||
		pv.Spec.PersistentVolumeReclaimPolicy != core.PersistentVolumeReclaimRetain {
		return false, fmt.Errorf("artifact alias volume %s does not match its source", pvName)
	}
	claim, err := ensure(ctx, r.client.CoreV1().PersistentVolumeClaims(destNS), destName, &core.PersistentVolumeClaim{
		ObjectMeta: meta.ObjectMeta{Name: destName, Namespace: destNS},
		Spec: core.PersistentVolumeClaimSpec{StorageClassName: ptr.To(""), VolumeName: pvName, VolumeMode: &mode, AccessModes: access,
			Resources: core.VolumeResourceRequirements{Requests: core.ResourceList{core.ResourceStorage: size}}},
	})
	if err != nil {
		return false, err
	}
	if claim.DeletionTimestamp != nil || claim.Spec.VolumeName != pvName || !slices.Equal(claim.Spec.AccessModes, access) ||
		(pv.Spec.ClaimRef.UID != "" && pv.Spec.ClaimRef.UID != claim.UID) {
		return false, fmt.Errorf("artifact alias claim %s/%s does not match its volume", destNS, destName)
	}
	return claim.Status.Phase == core.ClaimBound, nil
}
