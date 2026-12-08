package mcp

import (
	"context"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/storage"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	"io"
)

const WorkflowDescription = "Submit an Argo container workflow with sequential steps, a DAG, or a manifest"

// Service supplies the operations exposed by MCP tools.
type Service interface {
	BillingSummary(ctx context.Context, group string) (out api.BillingSummary, err error)
	BillingLedger(ctx context.Context, group string, limit, offset int) (out api.BillingLedger, err error)
	MonthBillingUsage(ctx context.Context, group string) (out api.BillingUsage, err error)
	GetArtifact(ctx context.Context, id string) (out api.Artifact, err error)
	SaveJobArtifact(ctx context.Context, uid string, req api.SaveJobArtifactRequest, group string) (api.ArtifactImport, error)
	RetryArchiveRecovery(ctx context.Context, id string, version int, group string) (map[string]string, error)
	GetExport(ctx context.Context, id string) (out api.DataExport, err error)
	Cancel(ctx context.Context, name string) error
	CancelExport(ctx context.Context, id string) error
	CancelWorkflow(ctx context.Context, name string) error
	CreateArtifact(ctx context.Context, req api.CreateArtifactRequest) (out api.Artifact, err error)
	CreateDevPod(ctx context.Context, req api.CreateDevPodRequest) (out api.DevPodInfo, err error)
	CreateVolume(ctx context.Context, req api.CreateVolumeRequest) (out api.VolumeInfo, err error)
	Datasets(ctx context.Context, group string) (out []api.DatasetInfo, err error)
	DeleteArtifact(ctx context.Context, id string) error
	DeleteArtifactVersion(ctx context.Context, id string, version int) error
	DeleteData(ctx context.Context, path string, recursive bool) error
	DeleteDevPod(ctx context.Context, name, uid string) error
	DeleteVolume(ctx context.Context, name string) error
	DeleteWorkflow(ctx context.Context, name string) error
	DevPodMetrics(ctx context.Context, name string) (api.WorkloadMetrics, error)
	Events(ctx context.Context, after int64, limit int) (out []api.PlatformEvent, err error)
	ExecDevPod(ctx context.Context, name string, input api.DevPodExecRequest) (out api.DevPodExecResult, err error)
	ExportData(ctx context.Context, req api.ExportRequest) (out api.DataExport, err error)
	Flavors(ctx context.Context) (out []api.FlavorInfo, err error)
	GetDevPod(ctx context.Context, name string) (out api.DevPodInfo, err error)
	WaitDevPod(ctx context.Context, name, uid string, timeoutSeconds int) (api.DevPodInfo, error)
	GetJob(ctx context.Context, name string) (out api.JobInfo, err error)
	WaitJob(ctx context.Context, name string, timeoutSeconds int) (api.JobInfo, error)
	GetWorkflow(ctx context.Context, name string) (out api.WorkflowInfo, err error)
	WaitWorkflowWindow(ctx context.Context, name string, timeoutSeconds int) (api.WorkflowInfo, error)
	Groups(ctx context.Context) (out []api.GroupMembership, err error)
	GetGroup(ctx context.Context, group string) (out api.Group, err error)
	LookupGroupMembers(ctx context.Context, group, q string) (out []api.GroupMemberCandidate, err error)
	RemoveGroupMember(ctx context.Context, group, tenant string) error
	SetGroupMember(ctx context.Context, group, tenant, role string) error
	Images(ctx context.Context) (out []api.ImageInfo, err error)
	ImportArtifact(ctx context.Context, id string, req api.ImportArtifactRequest) (api.ArtifactImport, error)
	JobMetrics(ctx context.Context, name string) (api.WorkloadMetrics, error)
	JobHistoryMetrics(ctx context.Context, uid, group string, limit int, after string) (out storage.MetricsPage, err error)
	Jobs(ctx context.Context, options api.JobListOptions) (out []api.JobInfo, err error)
	ListArtifacts(ctx context.Context, opt api.ArtifactListOptions, group string) (out api.ArtifactPage, err error)
	ListData(ctx context.Context, prefix string, recursive bool) (out api.DataListing, err error)
	ListDevPods(ctx context.Context) (out []api.DevPodInfo, err error)
	ListExports(ctx context.Context) (out []api.DataExport, err error)
	ListGitCredentials(ctx context.Context) (out []api.GitCredentialBinding, err error)
	ListSecrets(ctx context.Context) (out []api.SecretInfo, err error)
	ListStorageSources(ctx context.Context) ([]api.StorageSource, error)
	ListVolumes(ctx context.Context) (out []api.VolumeInfo, err error)
	StorageClasses(ctx context.Context) (out []config.StorageClass, err error)
	ListWorkflows(ctx context.Context) (out []api.WorkflowInfo, err error)
	Logs(ctx context.Context, name, pod string, tail int, follow bool, w io.Writer) error
	NewArtifactVersion(ctx context.Context, id string) (api.ArtifactVersion, error)
	PublishArtifact(ctx context.Context, id string, req api.PublishArtifactRequest) (out api.ArtifactVersion, err error)
	Quota(ctx context.Context, group string) (out api.QuotaResponse, err error)
	ResizeVolume(ctx context.Context, name string, req api.ResizeVolumeRequest) (out api.VolumeInfo, err error)
	RetryExport(ctx context.Context, id string) (api.DataExport, error)
	SetDefaultGroup(ctx context.Context, group string) error
	StartDevPod(ctx context.Context, name string) (out api.DevPodInfo, err error)
	StopDevPod(ctx context.Context, name string) (out api.DevPodInfo, err error)
	Submit(ctx context.Context, req api.SubmitJobRequest) (out api.JobInfo, err error)
	SubmitWorkflow(ctx context.Context, req api.SubmitWorkflowRequest) (out api.WorkflowInfo, err error)
	UpdateArtifact(ctx context.Context, id string, req api.ArtifactPatch) (out api.Artifact, err error)
	UpdateDevPod(ctx context.Context, name string, req api.UpdateDevPodRequest) (out api.DevPodInfo, err error)
	Usage(ctx context.Context, group string) (out api.UsageSummary, err error)
	UnpublishArtifact(ctx context.Context, id string) error
	WhoAmI(ctx context.Context) (api.UserInfo, error)
	DevPodLogExcerpt(ctx context.Context, name string, tail int, w io.Writer) error
	WorkflowLogs(ctx context.Context, name, node string, tail int, follow bool, w io.Writer) error
}
