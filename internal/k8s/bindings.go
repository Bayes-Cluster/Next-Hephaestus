package k8s

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/tenant"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	core "k8s.io/api/core/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const runDirectoryAnnotation = "next-hephaestus.io/run-directory"

type resolvedBinding struct {
	claim   string
	subPath string
	ro      bool
	claimRO bool
}

func artifactPath(kind, owner, name string, version int) string {
	if strings.HasPrefix(owner, "group/") {
		return path.Join(owner, kind+"s", name, fmt.Sprintf("v%d", version))
	}
	return path.Join(kind+"s", owner, name, fmt.Sprintf("v%d", version))
}

func privateArtifactPath(v api.ArtifactVersion) string {
	owner := ""
	if strings.HasPrefix(v.Owner, "group/") {
		owner = v.Owner
	}
	return artifactPath(v.Type, owner, v.Name, v.Version)
}

func (m *Storage) resolveBinding(ctx context.Context, ns string, b api.DataBinding) (resolvedBinding, error) {
	if b.Mode != "" && b.Mode != "ro" && b.Mode != "rw" {
		return resolvedBinding{}, invalid("bind mode must be ro or rw")
	}
	noWrites := api.Error{Code: "FORBIDDEN", Message: "shared artifacts and run directories are read-only"}
	if b.Type == "run" {
		if b.Mode == "rw" {
			return resolvedBinding{}, noWrites
		}
		if !config.IsLabel(b.Source) {
			return resolvedBinding{}, invalid("invalid run name")
		}
		obj, err := m.jobs.getObject(ctx, ns, b.Source)
		if err != nil {
			return resolvedBinding{}, err
		}
		dir := obj.object.GetAnnotations()[runDirectoryAnnotation]
		if dir == "" {
			return resolvedBinding{}, api.Error{Code: "NOT_FOUND", Message: "run has no retained working directory"}
		}
		return resolvedBinding{claim: m.cfg.Tenant.Workspace.Name, subPath: dir, ro: true}, nil
	}
	if b.Type != "artifact" {
		return resolvedBinding{}, invalid("unknown binding type %q", b.Type)
	}
	owner, ref, _ := strings.Cut(b.Source, "/")
	group := ""
	if owner == "group" && strings.Contains(ref, "/") {
		group, ref, _ = strings.Cut(ref, "/")
		if !config.ValidGroupID(group) {
			return resolvedBinding{}, invalid("invalid artifact group")
		}
	}
	name, version, _ := strings.Cut(ref, "@v")
	n, err := strconv.Atoi(version)
	if !config.IsLabel(owner) || !config.IsLabel(name) || err != nil || n < 1 || strconv.Itoa(n) != version {
		return resolvedBinding{}, invalid("artifact source must be owner/name@vN")
	}
	private := owner == "me"
	if !private && b.Mode == "rw" {
		return resolvedBinding{}, noWrites
	}
	if group != "" {
		if group != config.Group(ctx).ID {
			return resolvedBinding{}, api.Error{Code: "NOT_FOUND", Message: "artifact is unavailable"}
		}
		owner = "group/" + group
	}
	if owner == "public" && n == 1 {
		for _, d := range m.cfg.GroupDatasets(config.Group(ctx)) {
			if d.Name == name {
				return resolvedBinding{claim: d.PVCName, ro: true, claimRO: true}, nil
			}
		}
	}
	if m.dataStore == nil || m.cfg.StoragePool.SharedStorageClass == "" {
		return resolvedBinding{}, api.Error{Code: "NOT_FOUND", Message: "artifact is unavailable"}
	}
	v, err := m.dataStore.ArtifactBinding(ctx, ns, owner, name, n, private)
	if errors.Is(err, sql.ErrNoRows) {
		return resolvedBinding{}, api.Error{Code: "NOT_FOUND", Message: "artifact is unavailable"}
	}
	if err != nil {
		return resolvedBinding{}, err
	}
	if private {
		return resolvedBinding{claim: tenant.PrivateArtifacts, subPath: artifactPath(v.Type, "", v.Name, n), ro: b.Mode == "ro"}, nil
	}
	return resolvedBinding{claim: tenant.PublicArtifactsRO, subPath: artifactPath(v.Type, v.Owner, v.Name, n), ro: true, claimRO: true}, nil
}

func (m *Storage) retainRunDirectory(pod *core.PodSpec, dir string, git, multi bool) {
	main := &pod.Containers[0]
	main.Env = append(main.Env, core.EnvVar{Name: "HEPH_RUN_DIR", Value: "/heph-run"})
	main.VolumeMounts = append(main.VolumeMounts, core.VolumeMount{Name: "workspace", MountPath: "/heph-run", SubPath: dir})
	if git && !multi {
		pod.Volumes = slices.DeleteFunc(pod.Volumes, func(v core.Volume) bool { return v.Name == "source" })
		source := &pod.InitContainers[0].VolumeMounts[0]
		source.Name, source.SubPath = "workspace", dir
		for i := range main.VolumeMounts {
			if main.VolumeMounts[i].Name == "source" {
				main.VolumeMounts[i].Name, main.VolumeMounts[i].SubPath = "workspace", dir
			}
		}
	}
}

func (m *Storage) addBindings(ctx context.Context, ns string, bindings []api.DataBinding, paths map[string]bool, multi bool, pod *core.PodSpec) error {
	for _, b := range bindings {
		target := b.MountPath
		if !path.IsAbs(target) || target == "/" || path.Clean(target) != target ||
			strings.ContainsAny(target, ":\x00\r\n") || pathOverlap(target, "/var/run/secrets/kubernetes.io/serviceaccount") {
			return invalid("invalid bind path %q", target)
		}
		for mounted := range paths {
			if pathOverlap(target, mounted) {
				return invalid("bind path %q overlaps another mount", target)
			}
		}
		binding, err := m.resolveBinding(ctx, ns, b)
		if err != nil {
			return err
		}
		if multi {
			claim, err := m.client.CoreV1().PersistentVolumeClaims(ns).Get(ctx, binding.claim, meta.GetOptions{})
			if err != nil {
				return err
			}
			if !multiMountAllowed(claim.Spec.AccessModes) {
				return invalid("bind source requires ReadWriteMany or ReadOnlyMany for a multi-replica JobSet")
			}
		}
		key := fmt.Sprintf("bind-%s", binding.claim)
		if binding.claimRO {
			key = "ro-" + key
		}
		key = bindingVolumeName(key)
		// Reuse a workspace PV already mounted for the current run. A second
		// PVC source with a different read-only flag can conflict in CSI.
		i := slices.IndexFunc(pod.Volumes, func(v core.Volume) bool {
			claim := v.PersistentVolumeClaim
			return claim != nil && claim.ClaimName == binding.claim && claim.ReadOnly == binding.claimRO
		})
		if i >= 0 {
			key = pod.Volumes[i].Name
		} else {
			pod.Volumes = append(pod.Volumes, core.Volume{Name: key, VolumeSource: core.VolumeSource{
				PersistentVolumeClaim: &core.PersistentVolumeClaimVolumeSource{ClaimName: binding.claim, ReadOnly: binding.claimRO},
			}})
		}
		paths[target] = true
		main := &pod.Containers[0]
		main.VolumeMounts = append(main.VolumeMounts, core.VolumeMount{Name: key, MountPath: target, SubPath: binding.subPath, ReadOnly: binding.ro})
	}
	return nil
}
