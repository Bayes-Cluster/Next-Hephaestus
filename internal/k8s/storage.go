package k8s

import (
	"context"
	"crypto/sha256"
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	core "k8s.io/api/core/v1"
	apie "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
)

// exceedsCaps refuses a disk size above any of the flavor and platform caps. Creation and
// flavor resize share the check, so a resize cannot keep a limit the new flavor forbids.
func exceedsCaps(name string, size resource.Quantity, caps []string) error {
	for _, cap := range caps {
		if cap != "" && size.Cmp(resource.MustParse(cap)) > 0 {
			return invalid("%s_size exceeds the maximum of %s", name, cap)
		}
	}
	return nil
}

func (m *Storage) applyStorage(ctx context.Context, limits config.Server, ns string, opts api.WorkloadStorage, f api.FlavorInfo, multi bool, pod *core.PodSpec, plans *[]core.Secret) error {
	main := &pod.Containers[0]
	// A secret bound as a Git credential never reaches workload environment variables: the
	// main container's process tree could read the plaintext token.
	bound := map[string]string{}
	if len(opts.EnvSecrets) > 0 && m.dataStore != nil {
		tenant, err := m.dataStore.TenantByNamespace(ctx, ns)
		if err != nil {
			return err
		}
		bindings, err := m.dataStore.GitCredentials(ctx, tenant.ID)
		if err != nil {
			return err
		}
		for _, b := range bindings {
			bound[b.SecretName] = b.Host
		}
	}
	for _, name := range opts.EnvSecrets {
		if host := bound[name]; host != "" {
			return api.Error{Code: "CONFLICT", Message: fmt.Sprintf("secret %q is bound to Git host %q; unbind it before exporting it as environment variables", name, host)}
		}
		secret, err := m.vaultSecret(ctx, ns, name)
		if err != nil {
			return err
		}
		main.EnvFrom = append(main.EnvFrom, core.EnvFromSource{SecretRef: &core.SecretEnvSource{
			LocalObjectReference: core.LocalObjectReference{Name: secret.Name},
		}})
	}
	paths := map[string]bool{"/workspace": true, "/dev/shm": true, "/scratch": true}
	for _, mount := range main.VolumeMounts {
		paths[mount.MountPath] = true
	}
	addClaim := func(volume, claim, mountPath string, readOnly bool) {
		if !slices.ContainsFunc(pod.Volumes, func(v core.Volume) bool { return v.Name == volume }) {
			pod.Volumes = append(pod.Volumes, core.Volume{Name: volume, VolumeSource: core.VolumeSource{
				PersistentVolumeClaim: &core.PersistentVolumeClaimVolumeSource{ClaimName: claim},
			}})
		}
		main.VolumeMounts = append(main.VolumeMounts, core.VolumeMount{Name: volume, MountPath: mountPath, ReadOnly: readOnly})
	}
	if ptr.Deref(opts.MountWorkspace, true) {
		ws := m.cfg.Tenant.Workspace
		if multi {
			claim, err := m.client.CoreV1().PersistentVolumeClaims(ns).Get(ctx, ws.Name, meta.GetOptions{})
			if err != nil {
				return err
			}
			if !slices.Contains(claim.Spec.AccessModes, core.ReadWriteMany) {
				return invalid("multi-replica jobs require a ReadWriteMany workspace or mount_workspace: false")
			}
		}
	}
	for _, disk := range []struct {
		name, target, size string
		medium             core.StorageMedium
		caps               []string
	}{
		{"shm", "/dev/shm", opts.SHMSize, core.StorageMediumMemory, []string{f.Memory, f.MaxSHMSize, limits.MaxSHMSize}},
		{"scratch", "/scratch", opts.ScratchSize, "", []string{f.MaxScratchSize, limits.MaxScratchSize}},
	} {
		if disk.size == "" {
			continue
		}
		size, err := config.StorageQuantity(disk.size)
		if err != nil {
			return invalid("%s_size must be a positive storage quantity", disk.name)
		}
		if err := exceedsCaps(disk.name, size, disk.caps); err != nil {
			return err
		}
		pod.Volumes = append(pod.Volumes, core.Volume{Name: disk.name, VolumeSource: core.VolumeSource{
			EmptyDir: &core.EmptyDirVolumeSource{Medium: disk.medium, SizeLimit: &size},
		}})
		main.VolumeMounts = append(main.VolumeMounts, core.VolumeMount{Name: disk.name, MountPath: disk.target})
	}
	for _, mount := range opts.Mounts {
		target := mount.MountPath
		if !path.IsAbs(target) || target == "/" || path.Clean(target) != target || strings.ContainsAny(target, ":\x00\r\n") ||
			paths[target] || pathOverlap(target, "/var/run/secrets/kubernetes.io/serviceaccount") {
			return invalid("invalid, reserved or duplicate mount path %q", target)
		}
		paths[target] = true
		if mount.Type == "s3" || mount.Type == "ext-s3" {
			if err := m.transfers.addPrefetch(ctx, ns, mount, pod, plans); err != nil {
				return err
			}
			continue
		}
		if !config.IsName(mount.Name) {
			return invalid("invalid mount name %q", mount.Name)
		}
		var claimName string
		switch mount.Type {
		case "vol":
			claim, err := m.userClaim(ctx, ns, mount.Name)
			if apie.IsNotFound(err) {
				return invalid("volume %q is unavailable", mount.Name)
			}
			if err != nil {
				return err
			}
			if multi && !multiMountAllowed(claim.Spec.AccessModes) {
				return invalid("volume %q requires ReadWriteMany or ReadOnlyMany for a multi-replica job", mount.Name)
			}
			if len(claim.Spec.AccessModes) == 1 && claim.Spec.AccessModes[0] == core.ReadOnlyMany && !mount.ReadOnly {
				return invalid("volume %q requires a read-only mount", mount.Name)
			}
			claimName = claim.Name
		case "dataset":
			if !mount.ReadOnly {
				return invalid("dataset mounts must be read-only")
			}
			datasets, err := m.jobs.datasets(ctx, []string{mount.Name}, nil)
			if err != nil {
				return err
			}
			claimName = datasets[0].PVCName
		default:
			return invalid("unknown mount type %q", mount.Type)
		}
		digest := sha256.Sum256([]byte(claimName))
		addClaim(fmt.Sprintf("claim-%x", digest[:20]), claimName, target, mount.ReadOnly)
	}
	return m.addBindings(ctx, ns, opts.Bindings, paths, multi, pod)
}

func bindingVolumeName(key string) string {
	digest := sha256.Sum256([]byte(key))
	return fmt.Sprintf("bind-%x", digest[:20])
}

func pathOverlap(a, b string) bool {
	return a == b || strings.HasPrefix(a, b+"/") || strings.HasPrefix(b, a+"/")
}

func multiMountAllowed(modes []core.PersistentVolumeAccessMode) bool {
	return slices.Contains(modes, core.ReadWriteMany) || slices.Contains(modes, core.ReadOnlyMany)
}
