package api

import "time"

const (
	KindJob          = "job"
	KindPyTorch      = "pytorch"
	DefaultTailLines = 200
)

type ErrorResponse struct {
	Error Error `json:"error"`
}

type Error struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (e Error) Error() string { return e.Code + ": " + e.Message }

type AuthConfigResponse struct {
	IssuerURL string `json:"issuer_url"`
	ClientID  string `json:"client_id"`
}

type UserInfo struct {
	Username  string   `json:"username"`
	Groups    []string `json:"groups"`
	Namespace string   `json:"namespace"`
}

type FlavorInfo struct {
	Name           string   `json:"name" yaml:"name"`
	Description    string   `json:"description,omitempty" yaml:"description"`
	LocalQueue     string   `json:"local_queue" yaml:"local_queue"`
	CPU            string   `json:"cpu" yaml:"cpu"`
	Memory         string   `json:"memory" yaml:"memory"`
	GPU            int      `json:"gpu,omitempty" yaml:"gpu"`
	GPUMemMiB      int      `json:"gpu_mem_mib,omitempty" yaml:"gpu_mem_mib"`
	GPUCores       int      `json:"gpu_cores,omitempty" yaml:"gpu_cores"`
	SupportedKinds []string `json:"supported_kinds" yaml:"supported_kinds"`
}

type DatasetInfo struct {
	Name        string `json:"name" yaml:"name"`
	Description string `json:"description,omitempty" yaml:"description"`
	MountPath   string `json:"mount_path" yaml:"mount_path"`
}

type QuotaResponse struct {
	LocalQueue   QueueInfo `json:"local_queue"`
	ClusterQueue QueueInfo `json:"cluster_queue"`
}

type QueueInfo struct {
	Name               string                       `json:"name"`
	PendingWorkloads   int64                        `json:"pending_workloads"`
	ReservingWorkloads int64                        `json:"reserving_workloads"`
	AdmittedWorkloads  int64                        `json:"admitted_workloads"`
	NominalQuota       map[string]map[string]string `json:"nominal_quota,omitempty"`
	Usage              map[string]map[string]string `json:"usage,omitempty"`
	Reservation        map[string]map[string]string `json:"reservation,omitempty"`
}

type SubmitJobRequest struct {
	Name        string             `json:"name,omitempty"`
	Kind        string             `json:"kind"`
	Flavor      string             `json:"flavor"`
	Image       string             `json:"image"`
	Command     []string           `json:"command"`
	Env         map[string]string  `json:"env,omitempty"`
	Datasets    []string           `json:"datasets,omitempty"`
	Git         GitContext         `json:"git"`
	Distributed *DistributedConfig `json:"distributed,omitempty"`
}

type GitContext struct {
	RepoURL   string `json:"repo_url"`
	CommitSHA string `json:"commit_sha"`
	Patch     string `json:"patch,omitempty"`
}

type DistributedConfig struct {
	Workers int32 `json:"workers"`
}

type JobInfo struct {
	Name      string          `json:"name"`
	Kind      string          `json:"kind"`
	Flavor    string          `json:"flavor,omitempty"`
	Queue     string          `json:"queue,omitempty"`
	Status    string          `json:"status"`
	CreatedAt *time.Time      `json:"created_at,omitempty"`
	Pods      []PodStatusInfo `json:"pods"`
	Admission *AdmissionInfo  `json:"admission,omitempty"`
}

type AdmissionInfo struct {
	Admitted     bool   `json:"admitted"`
	ClusterQueue string `json:"cluster_queue,omitempty"`
	Reason       string `json:"reason,omitempty"`
	Message      string `json:"message,omitempty"`
}

type PodStatusInfo struct {
	Name     string `json:"name"`
	Phase    string `json:"phase"`
	Replica  string `json:"replica,omitempty"`
	Reason   string `json:"reason,omitempty"`
	ExitCode *int32 `json:"exit_code,omitempty"`
}

type LogEvent struct {
	Pod  string `json:"pod"`
	Line string `json:"line"`
}
