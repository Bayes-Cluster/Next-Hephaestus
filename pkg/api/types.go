package api

import "time"

const (
	KindJob          = "job"
	KindDevPod       = "devpod"
	KindWorkflow     = "workflow"
	DefaultTailLines = 200
)

type JobListOptions struct {
	After   string `json:"after,omitempty" jsonschema:"Continue history after the last returned job cursor"`
	Group   string `json:"group,omitempty" jsonschema:"Filter history by group"`
	History bool   `json:"history,omitempty" jsonschema:"Include persisted job history"`
	Limit   int    `json:"limit,omitempty" jsonschema:"Maximum matching jobs"`
	Status  string `json:"status,omitempty" jsonschema:"Job status (pending, queued, running, succeeded, or failed)"`
}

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
	AvatarState
	ID                  string   `json:"id"`
	Username            string   `json:"username"`
	Groups              []string `json:"groups"`
	Namespace           string   `json:"namespace"`
	Email               string   `json:"email"`
	Role                string   `json:"role"`
	Status              string   `json:"status"`
	AuthSource          string   `json:"auth_source"`
	BillingMode         string   `json:"billing_mode"`
	GiteaAuthSourcesURL string   `json:"gitea_auth_sources_url"`
	Issuer              string   `json:"-"`
	Subject             string   `json:"-"`
	EmailVerified       bool     `json:"-"`
	TenantID            string   `json:"-"`
}

type AvatarState struct {
	GravatarURL       string `json:"gravatar_url,omitempty"`
	AvatarSeed        string `json:"avatar_seed"`
	AvatarSource      string `json:"avatar_source"`
	AvatarGiteaSynced bool   `json:"avatar_gitea_synced"`
	AvatarURL         string `json:"avatar_url,omitempty"`
}

type FlavorInfo struct {
	EstimatedHourlyRateMicros *int64            `json:"estimated_hourly_rate_micros,omitempty" yaml:"-"`
	RateCurrency              string            `json:"rate_currency,omitempty" yaml:"-"`
	MaxSHMSize                string            `json:"max_shm_size,omitempty" yaml:"max_shm_size"`
	MaxScratchSize            string            `json:"max_scratch_size,omitempty" yaml:"max_scratch_size"`
	HourlyRateMicros          *int64            `json:"hourly_rate_micros,omitempty" yaml:"hourly_rate_micros"`
	CardMemoryMiB             int64             `json:"card_memory_mib,omitempty" yaml:"card_memory_mib"`
	Name                      string            `json:"name" yaml:"name"`
	Description               string            `json:"description,omitempty" yaml:"description"`
	CPU                       string            `json:"cpu" yaml:"cpu"`
	Memory                    string            `json:"memory" yaml:"memory"`
	GPU                       int               `json:"gpu,omitempty" yaml:"gpu"`
	GPUMemMiB                 int               `json:"gpu_mem_mib,omitempty" yaml:"gpu_mem_mib"`
	GPUCores                  int               `json:"gpu_cores,omitempty" yaml:"gpu_cores"`
	SupportedKinds            []string          `json:"supported_kinds" yaml:"supported_kinds"`
	IsolationProfile          string            `json:"isolation_profile,omitempty" yaml:"isolation_profile"`
	RuntimeClass              string            `json:"runtime_class,omitempty" yaml:"runtime_class"`
	NodeSelector              map[string]string `json:"node_selector,omitempty" yaml:"node_selector"`
	Tolerations               []Toleration      `json:"tolerations,omitempty" yaml:"tolerations"`
	MIGResource               string            `json:"mig_resource,omitempty" yaml:"mig_resource"`
}

// IsolationProfiles are the GPU isolation profiles a flavor can be restricted to. A tenant
// restricted to one of them can run only the flavors of that profile.
var IsolationProfiles = []string{"shared-vgpu", "exclusive-gpu", "mig"}

type Toleration struct {
	Key               string `json:"key" yaml:"key"`
	Operator          string `json:"operator,omitempty" yaml:"operator"`
	Value             string `json:"value,omitempty" yaml:"value"`
	Effect            string `json:"effect,omitempty" yaml:"effect"`
	TolerationSeconds *int64 `json:"toleration_seconds,omitempty" yaml:"toleration_seconds"`
}

type ImageInfo struct {
	Name         string `json:"name"`
	Image        string `json:"image"`
	Description  string `json:"description"`
	DefaultPorts []int  `json:"default_ports,omitempty"`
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
	Cohort             string                       `json:"cohort,omitempty"`
	PendingWorkloads   int64                        `json:"pending_workloads"`
	ReservingWorkloads int64                        `json:"reserving_workloads"`
	AdmittedWorkloads  int64                        `json:"admitted_workloads"`
	NominalQuota       map[string]map[string]string `json:"nominal_quota,omitempty"`
	Usage              map[string]map[string]string `json:"usage,omitempty"`
	Reservation        map[string]map[string]string `json:"reservation,omitempty"`
}

type SubmitJobRequest struct {
	WorkloadStorage
	ActiveDeadlineSeconds *int64            `json:"active_deadline_seconds,omitempty" jsonschema:"Job active deadline in seconds (minimum 1, starts on admission)"`
	BackoffLimit          *int32            `json:"backoff_limit,omitempty" jsonschema:"Job retry limit (0 to 5, default 0)"`
	Group                 string            `json:"group,omitempty" jsonschema:"Group to charge and queue under. Defaults to your default group"`
	Name                  string            `json:"name,omitempty" jsonschema:"Job name; auto-generated when omitted"`
	Flavor                string            `json:"flavor" jsonschema:"Compute flavor from list_flavors"`
	Image                 string            `json:"image" jsonschema:"Image name from list_images; a raw reference works only when no image catalog is configured"`
	Command               []string          `json:"command" jsonschema:"argv to run; the first entry is the executable"`
	Env                   map[string]string `json:"env,omitempty" jsonschema:"Environment variables for the workload container"`
	Datasets              []string          `json:"datasets,omitempty" jsonschema:"Dataset names from list_datasets to stage into the job"`
	Git                   GitContext        `json:"git" jsonschema:"Repository context the job checks out before running"`
	Replicas              *int32            `json:"replicas,omitempty" jsonschema:"Replica count (minimum 1, default 1)"`
}

type GitContext struct {
	RepoURL   string `json:"repo_url" jsonschema:"Repository URL to clone"`
	CommitSHA string `json:"commit_sha" jsonschema:"Commit to check out"`
	Patch     string `json:"patch,omitempty" jsonschema:"Unified diff applied on top of the commit"`
}

type WorkloadCloneConfig struct {
	Image                 string        `json:"image"`
	Command               []string      `json:"command,omitempty"`
	Bindings              []DataBinding `json:"bindings,omitempty"`
	Datasets              []string      `json:"datasets,omitempty"`
	Replicas              *int32        `json:"replicas,omitempty"`
	ActiveDeadlineSeconds *int64        `json:"active_deadline_seconds,omitempty"`
	BackoffLimit          *int32        `json:"backoff_limit,omitempty"`
	Mounts                []MountSpec   `json:"mounts,omitempty"`
}

type JobInfo struct {
	CloneConfig *WorkloadCloneConfig `json:"clone_config,omitempty"`
	Cursor      string               `json:"cursor,omitempty"`
	Group       string               `json:"group,omitempty"`
	Historical  bool                 `json:"historical,omitempty"`
	ExitCode    *int32               `json:"exit_code,omitempty"`
	StartedAt   *time.Time           `json:"started_at,omitempty"`
	FinishedAt  *time.Time           `json:"finished_at,omitempty"`
	Reason      string               `json:"reason,omitempty"`
	Name        string               `json:"name"`
	UID         string               `json:"uid"`
	Kind        string               `json:"kind"`
	Flavor      string               `json:"flavor,omitempty"`
	Queue       string               `json:"queue,omitempty"`
	Status      string               `json:"status"`
	CreatedAt   *time.Time           `json:"created_at,omitempty"`
	Pods        []PodStatusInfo      `json:"pods"`
	Admission   *AdmissionInfo       `json:"admission,omitempty"`
	Replicas    *int32               `json:"replicas,omitempty" jsonschema:"Replica count (minimum 1, default 1)"`
}

func (j JobInfo) Terminal() bool {
	return j.Status == "Succeeded" || j.Status == "Failed"
}

type AdmissionInfo struct {
	Admitted     bool   `json:"admitted"`
	ClusterQueue string `json:"cluster_queue,omitempty"`
	Reason       string `json:"reason,omitempty"`
	Message      string `json:"message,omitempty"`
}

type PodStatusInfo struct {
	LogPath  string `json:"log_path,omitempty"`
	UID      string `json:"uid,omitempty"`
	Name     string `json:"name"`
	Phase    string `json:"phase"`
	Replica  string `json:"replica,omitempty"`
	Reason   string `json:"reason,omitempty"`
	ExitCode *int32 `json:"exit_code,omitempty"`
}

type LogEvent struct {
	Pod    string `json:"pod"`
	Line   string `json:"line"`
	Cursor string `json:"cursor,omitempty"`
}

type CreateDevPodRequest struct {
	WorkloadStorage
	Group              string            `json:"group,omitempty" jsonschema:"Group to charge and queue under. Defaults to your default group"`
	Name               string            `json:"name,omitempty"`
	Flavor             string            `json:"flavor"`
	Image              string            `json:"image"`
	Datasets           []string          `json:"datasets,omitempty"`
	Env                map[string]string `json:"env,omitempty"`
	Ports              []int             `json:"ports,omitempty"`
	OnIdle             string            `json:"on_idle,omitempty" jsonschema:"Idle policy: stop, delete, or off"`
	IdleTimeoutMinutes int               `json:"idle_timeout_minutes,omitempty"`
	MaxRuntimeMinutes  int               `json:"max_runtime_minutes,omitempty" jsonschema:"Maximum running time in minutes; 0 uses the platform default, negative turns the limit off"`
	Git                *GitContext       `json:"git,omitempty" jsonschema:"Clone this external or managed repository into /workspace/devpods/<name> at create; patch is not supported"`
}

type DevPodInfo struct {
	CloneConfig        *WorkloadCloneConfig `json:"clone_config,omitempty"`
	Group              string               `json:"group,omitempty"`
	Name               string               `json:"name"`
	UID                string               `json:"uid"`
	Flavor             string               `json:"flavor"`
	Image              string               `json:"image"`
	GitPath            string               `json:"git_path,omitempty"`
	Queue              string               `json:"queue"`
	Status             string               `json:"status"`
	StopReason         string               `json:"stop_reason"`
	PodName            string               `json:"pod_name"`
	Ports              []int                `json:"ports"`
	CreatedAt          time.Time            `json:"created_at"`
	LastActiveAt       time.Time            `json:"last_active_at"`
	StartedAt          time.Time            `json:"started_at"`
	OnIdle             string               `json:"on_idle,omitempty"`
	IdleTimeoutMinutes int                  `json:"idle_timeout_minutes"`
	MaxRuntimeMinutes  int                  `json:"max_runtime_minutes"`
	Admission          *AdmissionInfo       `json:"admission,omitempty"`
}

// Settled reports whether a DevPod has reached a state a wait can return: Running, or stopped
// for any reason. Pending and Queued are transitional; a failed replica is Failed.
func (d DevPodInfo) Settled() bool {
	if d.StopReason != "" {
		return true
	}
	return d.Status == "Running" || d.Status == "Stopped" || d.Status == "Failed"
}

// TerminalMessage carries base64-encoded terminal bytes or a window size.
type TerminalStart struct {
	Type    string   `json:"type"`
	Command []string `json:"command"`
	Workdir string   `json:"workdir,omitempty"`
	Stdin   bool     `json:"stdin"`
	TTY     bool     `json:"tty"`
}

type TerminalMessage struct {
	Type     string `json:"type"`
	Data     []byte `json:"data,omitempty"`
	Width    uint16 `json:"width,omitempty"`
	Height   uint16 `json:"height,omitempty"`
	Message  string `json:"message,omitempty"`
	ExitCode *int   `json:"exit_code,omitempty"`
}

type SubmitWorkflowRequest struct {
	WorkloadStorage
	Group        string            `json:"group,omitempty" jsonschema:"Group to charge and queue under. Defaults to your default group"`
	Name         string            `json:"name,omitempty" jsonschema:"Workflow name; auto-generated when omitted"`
	ManifestYAML string            `json:"manifest_yaml,omitempty" jsonschema:"Full Argo Workflow manifest; exactly one of manifest_yaml, steps, or dag"`
	Steps        []WorkflowStep    `json:"steps,omitempty" jsonschema:"Sequential steps; exactly one of manifest_yaml, steps, or dag"`
	DAG          []WorkflowStep    `json:"dag,omitempty" jsonschema:"Steps whose dependencies order them; exactly one of manifest_yaml, steps, or dag"`
	RepoURL      string            `json:"repo_url,omitempty" jsonschema:"Repository URL every step checks out"`
	Commit       string            `json:"commit,omitempty" jsonschema:"Commit every step checks out"`
	Patch        string            `json:"patch,omitempty" jsonschema:"Unified diff applied on top of the commit"`
	Flavor       string            `json:"flavor,omitempty" jsonschema:"Compute flavor from list_flavors for every step"`
	Image        string            `json:"image,omitempty" jsonschema:"Default container image for steps without their own"`
	Datasets     []string          `json:"datasets,omitempty" jsonschema:"Dataset names from list_datasets to stage into every step"`
	Env          map[string]string `json:"env,omitempty" jsonschema:"Environment variables for every step"`
}

type WorkflowStep struct {
	Mounts       []MountSpec `json:"mounts,omitempty" jsonschema:"Storage mounts for this step"`
	Name         string      `json:"name" jsonschema:"Step name, referenced by dependencies"`
	Image        string      `json:"image,omitempty" jsonschema:"Container image; falls back to the workflow image"`
	Command      []string    `json:"command" jsonschema:"argv to run; the first entry is the executable"`
	Args         []string    `json:"args,omitempty" jsonschema:"Extra arguments appended to command"`
	Dependencies []string    `json:"dependencies,omitempty" jsonschema:"Step names this step waits for (dag only)"`
}

type WorkflowInfo struct {
	Group      string         `json:"group,omitempty"`
	UID        string         `json:"uid,omitempty"`
	Name       string         `json:"name"`
	Status     string         `json:"status"`
	CreatedAt  time.Time      `json:"created_at"`
	FinishedAt *time.Time     `json:"finished_at,omitempty"`
	Nodes      []WorkflowNode `json:"nodes"`
}

func (w WorkflowInfo) Terminal() bool {
	return w.Status == "Succeeded" || w.Status == "Failed" || w.Status == "Error"
}

type WorkflowNode struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	DisplayName string `json:"display_name"`
	Type        string `json:"type"`
	Phase       string `json:"phase"`
	PodName     string `json:"pod_name,omitempty"`
	Message     string `json:"message,omitempty"`
}

// UsageSummary counts active workloads in the caller's namespace for the selected group.
// The Overview Active Workloads card sums the three counts for that group.
type UsageSummary struct {
	Username          string        `json:"username"`
	Namespace         string        `json:"namespace"`
	ClusterQueue      string        `json:"cluster_queue"`
	Cohort            string        `json:"cohort"`
	ActiveJobs        int           `json:"active_jobs"`
	ActiveDevPods     int           `json:"active_devpods"`
	ActiveWorkflows   int           `json:"active_workflows"`
	Quota             QuotaResponse `json:"quota"`
	IsolationProfiles []string      `json:"isolation_profiles"`
}
