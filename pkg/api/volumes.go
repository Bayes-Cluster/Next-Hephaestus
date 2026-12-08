package api

import (
	"fmt"
	"strings"
	"time"
)

type WorkloadStorage struct {
	EnvSecrets     []string      `json:"env_secrets,omitempty" jsonschema:"Secret names to expose as environment variables"`
	MountWorkspace *bool         `json:"mount_workspace,omitempty" jsonschema:"Mount the tenant workspace at /workspace (default true)"`
	SHMSize        string        `json:"shm_size,omitempty" jsonschema:"Shared-memory size as a Kubernetes quantity, capped by the flavor, e.g. 8Gi"`
	ScratchSize    string        `json:"scratch_size,omitempty" jsonschema:"Scratch size as a Kubernetes quantity, capped by the flavor, e.g. 100Gi"`
	Mounts         []MountSpec   `json:"mounts,omitempty" jsonschema:"Volumes, datasets, or S3 sources to mount into the workload"`
	Bindings       []DataBinding `json:"bindings,omitempty" jsonschema:"Catalog dataset bindings to stage before the workload starts"`
}

type MountSpec struct {
	Type      string `json:"type" jsonschema:"vol, dataset (always read-only), s3, or ext-s3 (an // name mounts it read-only)"`
	Name      string `json:"name" jsonschema:"Volume, dataset, or storage-source name the type refers to"`
	MountPath string `json:"mount_path" jsonschema:"Absolute container path to mount at"`
	ReadOnly  bool   `json:"read_only,omitempty" jsonschema:"Mount read-only"`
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
	Name         string `json:"name" jsonschema:"Volume name; becomes the PVC name, so a DNS-compatible name"`
	Size         string `json:"size" jsonschema:"Capacity as a Kubernetes quantity, e.g. 10Gi"`
	StorageClass string `json:"storage_class,omitempty" jsonschema:"StorageClass from list_storage_classes; omit for the platform default"`
	AccessMode   string `json:"access_mode,omitempty" jsonschema:"An access mode the StorageClass allows, e.g. ReadWriteOnce; defaults to the class's first"`
}

type ResizeVolumeRequest struct {
	Size string `json:"size" jsonschema:"New capacity as a Kubernetes quantity, e.g. 20Gi; grow only"`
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
