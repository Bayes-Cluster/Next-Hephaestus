package tenant

import (
	"context"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	core "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	"k8s.io/apimachinery/pkg/api/resource"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/util/retry"
)

func datasetSize(d config.Dataset) string {
	if d.Size == "" {
		return "1Gi"
	}
	return d.Size
}

func (r *Reconciler) ensureStorageQuota(ctx context.Context, ns string, ws config.Workspace, datasets []config.Dataset) error {
	size, count := r.cfg.Tenant.StorageLimits(config.Governance(ctx))
	reserved := map[string]resource.Quantity{ws.Name: resource.MustParse(ws.Size)}
	if r.cfg.StoragePool.SharedStorageClass != "" {
		// The read-only alias consumes Kubernetes quota counters but no tenant
		// capacity. Reserve its exact request separately from the tenant budget.
		reserved[PublicArtifactsRO] = resource.MustParse(publicPoolSize)
	}
	for _, d := range datasets {
		reserved[d.PVCName] = resource.MustParse(datasetSize(d))
	}
	claims, err := r.client.CoreV1().PersistentVolumeClaims(ns).List(ctx, meta.ListOptions{})
	if err != nil {
		return err
	}
	for _, claim := range claims.Items {
		if claim.Labels[VolumeManagerLabel] == UserVolume || claim.Name == PrivateArtifacts {
			continue
		}
		requested := claim.Spec.Resources.Requests.Storage()
		if planned := reserved[claim.Name]; requested.Cmp(planned) > 0 {
			reserved[claim.Name] = *requested
		} else {
			reserved[claim.Name] = planned
		}
	}
	for _, request := range reserved {
		size.Add(request)
	}
	hard := core.ResourceList{
		core.ResourceRequestsStorage:        size,
		core.ResourcePersistentVolumeClaims: *resource.NewQuantity(int64(count)+int64(len(reserved)), resource.DecimalSI),
	}
	client := r.client.CoreV1().ResourceQuotas(ns)
	const name = "hephaestus-storage"
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		quota, err := ensure(ctx, client, name, &core.ResourceQuota{
			ObjectMeta: meta.ObjectMeta{Name: name, Namespace: ns},
			Spec:       core.ResourceQuotaSpec{Hard: hard},
		})
		if err != nil || equality.Semantic.DeepEqual(quota.Spec.Hard, hard) {
			return err
		}
		quota.Spec.Hard = hard
		_, err = client.Update(ctx, quota, meta.UpdateOptions{})
		return err
	})
}
