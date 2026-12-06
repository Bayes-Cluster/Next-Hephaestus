package api

import (
	"fmt"
	"strings"
	"time"
)

type WorkloadStorage struct {
	EnvSecrets     []string      `json:"env_secrets,omitempty"`
	MountWorkspace *bool         `json:"mount_workspace,omitempty"`
	SHMSize        string        `json:"shm_size,omitempty"`
	ScratchSize    string        `json:"scratch_size,omitempty"`
	Mounts         []MountSpec   `json:"mounts,omitempty"`
	Bindings       []DataBinding `json:"bindings,omitempty"`
}

type MountSpec struct {
	Type      string `json:"type"`
	Name      string `json:"name"`
	MountPath string `json:"mount_path"`
	ReadOnly  bool   `json:"read_only,omitempty"`
}

func ParseMount(spec string) (MountSpec, error) {
	fields := strings.Split(spec, ":")
	if (len(fields) != 3 && len(fields) != 4) || (len(fields) == 4 && fields[3] != "ro") {
		return MountSpec{}, fmt.Errorf("invalid mount %q (expected scheme:source:/path[:ro])", spec)
	}
	m := MountSpec{Type: fields[0], Name: fields[1], MountPath: fields[2], ReadOnly: len(fields) == 4}
	if (m.Type == "s3" || m.Type == "ext-s3") && strings.HasPrefix(m.Name, "//") {
		m.Name, m.ReadOnly = strings.TrimPrefix(m.Name, "//"), true
		return m, nil
	}
	if (m.Type != "vol" && m.Type != "dataset") || (m.Type == "dataset" && !m.ReadOnly) {
		return MountSpec{}, fmt.Errorf("invalid mount %q (dataset mounts require :ro)", spec)
	}
	return m, nil
}

type CreateVolumeRequest struct {
	Name         string `json:"name"`
	Size         string `json:"size"`
	StorageClass string `json:"storage_class,omitempty"`
	AccessMode   string `json:"access_mode,omitempty"`
}

type ResizeVolumeRequest struct {
	Size string `json:"size"`
}

type VolumeInfo struct {
	Name         string      `json:"name"`
	StorageClass string      `json:"storage_class"`
	AccessMode   string      `json:"access_mode"`
	Size         string      `json:"size"`
	ActualSize   string      `json:"actual_size"`
	ResizeStatus string      `json:"resize_status"`
	Phase        string      `json:"phase"`
	CreatedAt    time.Time   `json:"created_at"`
	MountedBy    []VolumeUse `json:"mounted_by"`
}

// VolumeUse names one workload that mounts a volume. A stopped DevPod still lists here as a
// hint, but no longer blocks deleting the volume it mounted.
type VolumeUse struct {
	Kind    string `json:"kind"`
	Name    string `json:"name"`
	Stopped bool   `json:"stopped"`
}
