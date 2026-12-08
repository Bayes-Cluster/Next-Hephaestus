package k8s

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/storage"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/store"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	core "k8s.io/api/core/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
)

const (
	prefetchLabel  = "hephaestus.dev/s3-prefetch"
	prefetchTenant = "hephaestus.dev/tenant-id"
	prefetchPrefix = "hephaestus.dev/object-prefix"
	prefetchExpiry = "hephaestus.dev/expires-at"
	syncBinary     = "/usr/local/bin/hephaestus-server"
)

func (m *Transfers) ConfigureData(db *store.Store) error {
	client, err := storage.New(m.cfg.ObjectStorage)
	if err != nil {
		return err
	}
	m.objectStorage, m.dataStore = client, db
	m.syncImage = m.cfg.ObjectStorage.SyncImage
	if m.syncImage == "" {
		m.syncImage = os.Getenv("HEPH_SERVER_IMAGE")
	}
	if m.syncImage == "" {
		m.syncImage = "hephaestus-server:phase5"
	}
	return nil
}

func (m *Transfers) ObjectStorage() *storage.S3 { return m.objectStorage }

func (m *Transfers) createPrefetch(ctx context.Context, ns string, plans []core.Secret, version, kind string, owner meta.Object) error {
	for _, secret := range plans {
		secret.OwnerReferences = []meta.OwnerReference{{APIVersion: version, Kind: kind, Name: owner.GetName(), UID: owner.GetUID(), Controller: ptr.To(true)}}
		if _, err := m.client.CoreV1().Secrets(ns).Create(ctx, &secret, meta.CreateOptions{}); err != nil {
			return err
		}
	}
	return nil
}

func syncSecurity() *core.SecurityContext {
	return &core.SecurityContext{RunAsNonRoot: ptr.To(true), RunAsUser: ptr.To(int64(65532)), RunAsGroup: ptr.To(int64(65532)),
		AllowPrivilegeEscalation: ptr.To(false), ReadOnlyRootFilesystem: ptr.To(true),
		Capabilities: &core.Capabilities{Drop: []core.Capability{"ALL"}}, SeccompProfile: &core.SeccompProfile{Type: core.SeccompProfileTypeRuntimeDefault}}
}

func (m *Transfers) externalTransfer(ctx context.Context, tenant, ns, target string) (string, []core.EnvVar, error) {
	if tenant == "" || m.dataStore == nil {
		return "", nil, invalid("persistent tenant identity is required")
	}
	name, prefix, err := storage.ExternalTarget(target)
	if err != nil {
		return "", nil, err
	}
	if !config.IsLabel(name) {
		return "", nil, invalid("invalid external source name")
	}
	source, err := m.dataStore.StorageSource(ctx, tenant, name)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil, api.Error{Code: "NOT_FOUND", Message: "external storage source unavailable"}
	}
	if err != nil {
		return "", nil, err
	}
	if err := m.storage.ValidateSourceSecret(ctx, ns, source.SecretName); err != nil {
		return "", nil, err
	}
	spec, err := json.Marshal(storage.ExternalTransfer{Source: source, Prefix: prefix})
	if err != nil {
		return "", nil, err
	}
	env := []core.EnvVar{}
	for _, key := range []string{"ACCESS_KEY_ID", "SECRET_ACCESS_KEY"} {
		env = append(env, core.EnvVar{Name: key, ValueFrom: &core.EnvVarSource{SecretKeyRef: &core.SecretKeySelector{
			LocalObjectReference: core.LocalObjectReference{Name: secretPrefix + source.SecretName}, Key: key,
		}}})
	}
	return string(spec), env, nil
}

func (m *Transfers) addPrefetch(ctx context.Context, ns string, mount api.MountSpec, pod *core.PodSpec, plans *[]core.Secret) error {
	id := config.Governance(ctx).ID
	name, err := randomName("s3-prefetch-")
	if err != nil {
		return err
	}
	init := core.Container{Name: name, Image: m.syncImage, Command: []string{syncBinary}, SecurityContext: syncSecurity(),
		VolumeMounts: []core.VolumeMount{{Name: name, MountPath: "/data"}}}
	if mount.Type == "ext-s3" {
		spec, env, err := m.externalTransfer(ctx, id, ns, mount.Name)
		if err != nil {
			return err
		}
		init.Args, init.Env = []string{"storage-helper", "prefetch-external", spec, "/data"}, env
	} else {
		if m.objectStorage == nil || id == "" {
			return invalid("platform object storage and persistent tenant identity are required")
		}
		prefix, err := storage.Relative(mount.Name)
		if err != nil {
			return err
		}
		if plans == nil {
			return errors.New("missing prefetch collector")
		}
		secret := core.Secret{ObjectMeta: meta.ObjectMeta{Name: name, Namespace: ns,
			Labels:      map[string]string{prefetchLabel: "true"},
			Annotations: map[string]string{prefetchTenant: id, prefetchPrefix: prefix}}, Type: core.SecretTypeOpaque}
		if err := m.writeManifest(ctx, &secret); err != nil {
			return err
		}
		*plans = append(*plans, secret)
		init.Args = []string{"storage-helper", "prefetch", "/manifest/downloads.json", "/data"}
		authVolume := name + "-manifest"
		pod.Volumes = append(pod.Volumes, core.Volume{Name: authVolume, VolumeSource: core.VolumeSource{
			Secret: &core.SecretVolumeSource{SecretName: name, DefaultMode: ptr.To(int32(0444))},
		}})
		init.VolumeMounts = append(init.VolumeMounts, core.VolumeMount{Name: authVolume, MountPath: "/manifest", ReadOnly: true})
	}
	pod.Volumes = append(pod.Volumes, core.Volume{Name: name, VolumeSource: core.VolumeSource{EmptyDir: &core.EmptyDirVolumeSource{}}})
	pod.InitContainers = append(pod.InitContainers, init)
	main := &pod.Containers[0]
	main.VolumeMounts = append(main.VolumeMounts, core.VolumeMount{Name: name, MountPath: mount.MountPath, ReadOnly: true})
	return nil
}

func (m *Transfers) writeManifest(ctx context.Context, secret *core.Secret) error {
	manifest, err := m.objectStorage.DownloadManifest(ctx, secret.Annotations[prefetchTenant], secret.Annotations[prefetchPrefix])
	if err != nil {
		return err
	}
	data, err := json.Marshal(manifest)
	if err != nil {
		return err
	}
	if len(data) > 950<<10 {
		return invalid("prefetch manifest is too large, use a narrower prefix")
	}
	secret.Annotations[prefetchExpiry] = manifest.ExpiresAt.Format(time.RFC3339)
	secret.Data = map[string][]byte{"downloads.json": data}
	return nil
}

func (m *Transfers) RunPrefetchRefresh(ctx context.Context) {
	if m.objectStorage == nil {
		return
	}
	timer := time.NewTicker(time.Minute)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			m.refreshPrefetch(ctx)
		}
	}
}

// refreshDevPodPrefetch rewrites the prefetch manifests a DevPod owns as it starts: the
// periodic refresh skips stopped DevPods, so the start itself must hand the new pod's init
// containers presigned URLs that outlive the stop.
func (m *Transfers) refreshDevPodPrefetch(ctx context.Context, ns string, uid types.UID) {
	if m.objectStorage == nil || m.dataStore == nil {
		return
	}
	secrets, err := m.client.CoreV1().Secrets(ns).List(ctx, meta.ListOptions{LabelSelector: prefetchLabel + "=true"})
	if err != nil {
		slog.Warn("list prefetch manifests on DevPod start failed", "namespace", ns)
		return
	}
	for i := range secrets.Items {
		secret := &secrets.Items[i]
		if owner := meta.GetControllerOf(secret); owner == nil || owner.UID != uid {
			continue
		}
		if err := m.writeManifest(ctx, secret); err == nil {
			_, err = m.client.CoreV1().Secrets(ns).Update(ctx, secret, meta.UpdateOptions{})
		}
		if err != nil && ctx.Err() == nil {
			slog.Warn("refresh prefetch manifest on DevPod start failed", "namespace", ns, "name", secret.Name)
		}
	}
}

func (m *Transfers) refreshPrefetch(ctx context.Context) {
	all, err := m.client.CoreV1().Secrets("").List(ctx, meta.ListOptions{LabelSelector: prefetchLabel + "=true"})
	if err != nil {
		if ctx.Err() == nil {
			slog.Warn("list prefetch manifests failed")
		}
		return
	}
	for _, secret := range all.Items {
		expires, _ := time.Parse(time.RFC3339, secret.Annotations[prefetchExpiry])
		if time.Until(expires) > 5*time.Minute || secret.DeletionTimestamp != nil || len(secret.OwnerReferences) != 1 {
			continue
		}
		if !m.workloadOwnerLive(secret.Namespace, secret.OwnerReferences[0]) {
			// A finished workload never reads its manifest again, and a stopped DevPod
			// gets fresh manifests when it starts.
			continue
		}
		tenant, err := m.dataStore.Tenant(ctx, secret.Annotations[prefetchTenant])
		if err != nil || tenant.Namespace != secret.Namespace || tenant.Status != "active" {
			continue
		}
		if err = m.writeManifest(ctx, &secret); err == nil {
			_, err = m.client.CoreV1().Secrets(secret.Namespace).Update(ctx, &secret, meta.UpdateOptions{})
		}
		if err != nil && ctx.Err() == nil {
			slog.Warn("refresh prefetch manifest failed", "namespace", secret.Namespace, "name", secret.Name)
		}
	}
}
