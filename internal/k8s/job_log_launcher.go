package k8s

import (
	core "k8s.io/api/core/v1"
	"k8s.io/utils/ptr"
)

const workspaceLogAnnotation = "next-hephaestus.io/workspace-log-directory"

func addJobLogLauncher(pod *core.PodSpec, image string) {
	const helper = "/heph-helper/hephaestus-server"
	mount := core.VolumeMount{Name: "heph-helper", MountPath: "/heph-helper"}
	security := syncSecurity()
	security.RunAsNonRoot = ptr.To(false)
	security.RunAsUser, security.RunAsGroup = ptr.To(int64(0)), ptr.To(int64(0))
	pod.Volumes = append(pod.Volumes, core.Volume{Name: mount.Name, VolumeSource: core.VolumeSource{EmptyDir: &core.EmptyDirVolumeSource{}}})
	pod.InitContainers = append(pod.InitContainers, core.Container{
		Name: mount.Name, Image: image, Command: []string{syncBinary, "storage-helper", "install-log-helper", helper},
		SecurityContext: security, VolumeMounts: []core.VolumeMount{mount},
	})
	main := &pod.Containers[0]
	mount.ReadOnly = true
	main.VolumeMounts = append(main.VolumeMounts, mount)
	main.Env = append(main.Env, core.EnvVar{Name: "HEPH_LOG_POD", ValueFrom: &core.EnvVarSource{FieldRef: &core.ObjectFieldSelector{FieldPath: "metadata.name"}}})
	main.Command = append([]string{helper, "storage-helper", "run-with-log", "/heph-run/logs/$(HEPH_LOG_POD).log"}, main.Command...)
}
