package server

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/mcp"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/proxy"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/storage"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
)

type remoteService struct{ server }

var _ mcp.Service = remoteService{}

// prepare authorizes an MCP call at the route's access level. A mutation (write tools) always
// reconciles synchronously; every other tool goes through the ensure cache.
func (s remoteService) prepare(ctx context.Context, level access, mutation bool) (context.Context, api.UserInfo, error) {
	caller, ok := ctx.Value(remoteCallerKey{}).(remoteCaller)
	if !ok {
		return ctx, api.UserInfo{}, denied("UNAUTHENTICATED", "valid bearer token required")
	}
	user := caller.user
	var tenant api.AdminTenantInfo
	if caller.patTenant != nil {
		tenant = *caller.patTenant
	} else if s.db != nil {
		var err error
		tenant, err = s.identifyBearer(ctx, user)
		if err != nil {
			return ctx, user, denied("UNAVAILABLE", "tenant is unavailable")
		}
		user = s.user(tenant, user.Groups)
	}
	return s.prepareOperation(ctx, user, tenant, level, mutation)
}

// prepareGroup prepares a call that acts on a group-scoped resource and records the caller's
// default group in the context.
func (s remoteService) prepareGroup(ctx context.Context, level access, group string) (context.Context, api.UserInfo, error) {
	ctx, user, err := s.prepare(ctx, level, false)
	if err != nil {
		return ctx, user, err
	}
	ctx, err = s.withGroup(ctx, user, group)
	return ctx, user, err
}

func remoteError(err error) error {
	if err == nil {
		return nil
	}
	return publicError(err)
}

func remoteArtifactError(err error) error {
	if errors.Is(err, sql.ErrNoRows) {
		return denied("NOT_FOUND", "artifact or version is unavailable")
	}
	return remoteError(err)
}

func (s remoteService) prepareArtifact(ctx context.Context) (context.Context, api.UserInfo, error) {
	ctx, user, err := s.prepare(ctx, accessActive, true)
	if err == nil && s.db == nil {
		err = denied("UNAVAILABLE", "persistent storage is unavailable")
	}
	return ctx, user, err
}

func (s remoteService) NewArtifactVersion(ctx context.Context, id string) (api.ArtifactVersion, error) {
	ctx, user, err := s.prepareArtifact(ctx)
	if err != nil {
		return api.ArtifactVersion{}, err
	}
	if !validRemoteName(id) {
		return api.ArtifactVersion{}, invalidRemoteName()
	}
	out, err := s.doNewArtifactVersion(ctx, user, id)
	return out, remoteArtifactError(err)
}

func (s remoteService) ImportArtifact(ctx context.Context, id string, req api.ImportArtifactRequest) (api.ArtifactImport, error) {
	ctx, user, err := s.prepareArtifact(ctx)
	if err != nil {
		return api.ArtifactImport{}, err
	}
	if !validRemoteName(id) {
		return api.ArtifactImport{}, invalidRemoteName()
	}
	out, err := s.doImportArtifact(ctx, user, id, req)
	return out, remoteArtifactError(err)
}

// GetArtifact reads one artifact by ID, wherever the caller may read it, including the static
// artifacts the platform serves itself. A read, so the namespace is not reconciled, and the
// static lookup resolves the caller's default group like REST and stdio do.
func (s remoteService) GetArtifact(ctx context.Context, id string) (api.Artifact, error) {
	ctx, user, err := s.prepare(ctx, accessActiveNoEnsure, false)
	if err != nil {
		return api.Artifact{}, err
	}
	if !validRemoteName(id) {
		return api.Artifact{}, invalidRemoteName()
	}
	if s.db == nil {
		return api.Artifact{}, denied("UNAVAILABLE", "persistent storage is unavailable")
	}
	ctx, err = s.withGroup(ctx, user, "")
	if err != nil {
		return api.Artifact{}, err
	}
	a, err := s.db.Artifact(ctx, user.TenantID, id)
	if errors.Is(err, sql.ErrNoRows) {
		for _, static := range s.jobs.Transfers.StaticArtifacts(ctx) {
			if static.ID == id {
				a, err = static, nil
				break
			}
		}
	}
	return a, remoteArtifactError(err)
}

func (s remoteService) SaveJobArtifact(ctx context.Context, uid string, req api.SaveJobArtifactRequest, group string) (api.ArtifactImport, error) {
	ctx, user, err := s.prepareArtifact(ctx)
	if err != nil {
		return api.ArtifactImport{}, err
	}
	if !validRemoteName(uid) {
		return api.ArtifactImport{}, invalidRemoteName()
	}
	out, err := s.doSaveJobArtifact(ctx, user, group, uid, req)
	return out, remoteArtifactError(err)
}

func (s remoteService) RetryArchiveRecovery(ctx context.Context, id string, version int, group string) (map[string]string, error) {
	ctx, user, err := s.prepareGroup(ctx, accessPending, group)
	if err != nil {
		return nil, err
	}
	if !validRemoteName(id) {
		return nil, invalidRemoteName()
	}
	if s.db == nil {
		return nil, denied("UNAVAILABLE", "persistent storage is unavailable")
	}
	v, err := s.db.PrivateArtifactVersion(ctx, user.TenantID, id, version)
	if err != nil {
		return nil, remoteArtifactError(err)
	}
	if err := s.db.ResumeArchiveRecovery(ctx, user.TenantID, config.Group(ctx).ID, v.ID); err != nil {
		return nil, remoteArtifactError(err)
	}
	return map[string]string{"id": id, "status": "recovery_requested"}, nil
}

func (s remoteService) GetExport(ctx context.Context, id string) (api.DataExport, error) {
	ctx, user, err := s.prepare(ctx, accessActiveNoEnsure, false)
	if err != nil {
		return api.DataExport{}, err
	}
	if !validRemoteName(id) {
		return api.DataExport{}, invalidRemoteName()
	}
	if err := s.requireDataStore(user); err != nil {
		return api.DataExport{}, err
	}
	out, err := s.findExport(ctx, user, id)
	return out, remoteError(err)
}

func (s remoteService) BillingLedger(ctx context.Context, group string, limit, offset int) (api.BillingLedger, error) {
	ctx, user, err := s.prepareGroup(ctx, accessPending, group)
	if err != nil {
		return api.BillingLedger{}, err
	}
	if s.db == nil {
		return api.BillingLedger{}, denied("UNAVAILABLE", "persistent storage is unavailable")
	}
	// A plain member reads their own rows; a group or platform administrator reads the group's.
	member, err := s.billingMemberScope(ctx, user)
	if err != nil {
		return api.BillingLedger{}, remoteError(err)
	}
	entries, total, err := s.db.Ledger(ctx, config.Group(ctx).ID, member, limit, offset)
	if err != nil {
		return api.BillingLedger{}, remoteError(err)
	}
	if entries == nil {
		entries = []api.LedgerEntry{}
	}
	rates, ratesErr := s.activeRates(ctx)
	if ratesErr != nil {
		return api.BillingLedger{}, remoteError(ratesErr)
	}
	return api.BillingLedger{Entries: entries, Total: total, Currency: rates.Currency}, remoteError(err)
}

// MonthBillingUsage reads the month-to-date usage buckets. The daily aggregate keeps its own
// response shape on REST and is not part of this tool.
func (s remoteService) MonthBillingUsage(ctx context.Context, group string) (api.BillingUsage, error) {
	ctx, user, err := s.prepareGroup(ctx, accessPending, group)
	if err != nil {
		return api.BillingUsage{}, err
	}
	if s.db == nil {
		return api.BillingUsage{}, denied("UNAVAILABLE", "persistent storage is unavailable")
	}
	member, err := s.billingMemberScope(ctx, user)
	if err != nil {
		return api.BillingUsage{}, remoteError(err)
	}
	now := time.Now().UTC()
	buckets, err := s.db.Usage(ctx, config.Group(ctx).ID, member, monthStart(now), now)
	if err != nil {
		return api.BillingUsage{}, remoteError(err)
	}
	if buckets == nil {
		buckets = []api.UsageBucket{}
	}
	rates, ratesErr := s.activeRates(ctx)
	if ratesErr != nil {
		return api.BillingUsage{}, remoteError(ratesErr)
	}
	return api.BillingUsage{Buckets: buckets, Currency: rates.Currency}, remoteError(err)
}

func (s remoteService) WhoAmI(ctx context.Context) (api.UserInfo, error) {
	_, user, err := s.prepare(ctx, accessOpen, false)
	return user, err
}

func (s remoteService) JobMetrics(ctx context.Context, name string) (api.WorkloadMetrics, error) {
	ctx, user, err := s.prepare(ctx, accessActive, false)
	if err != nil {
		return api.WorkloadMetrics{}, err
	}
	if !validRemoteName(name) {
		return api.WorkloadMetrics{}, invalidRemoteName()
	}
	out, err := s.jobs.Observer.JobMetrics(ctx, user.Namespace, name)
	return out, remoteError(err)
}

// JobHistoryMetrics reads one page of a job's training metric curves, the same data the REST
// route serves. The core keeps a terminal job on its persisted state, so repeated calls never
// re-create the helper Job. A limit of zero takes the server's page size; any other limit
// reaches the core as its decimal string, so out-of-range values are refused.
func (s remoteService) JobHistoryMetrics(ctx context.Context, uid, group string, limit int, after string) (storage.MetricsPage, error) {
	ctx, user, err := s.prepareGroup(ctx, accessPending, group)
	if err != nil {
		return storage.MetricsPage{}, err
	}
	if !validRemoteName(uid) {
		return storage.MetricsPage{}, invalidRemoteName()
	}
	rawLimit := ""
	if limit != 0 {
		rawLimit = strconv.Itoa(limit)
	}
	page, err := s.doJobHistoryMetrics(ctx, user, uid, after, rawLimit, false)
	return page, remoteError(err)
}

func (s remoteService) DevPodMetrics(ctx context.Context, name string) (api.WorkloadMetrics, error) {
	ctx, user, err := s.prepare(ctx, accessActive, false)
	if err != nil {
		return api.WorkloadMetrics{}, err
	}
	if !validRemoteName(name) {
		return api.WorkloadMetrics{}, invalidRemoteName()
	}
	out, err := s.jobs.Observer.DevPodMetrics(ctx, user.Namespace, name)
	return out, remoteError(err)
}

func (s remoteService) ListStorageSources(ctx context.Context) ([]api.StorageSource, error) {
	ctx, user, err := s.prepare(ctx, accessActive, false)
	if err != nil {
		return nil, err
	}
	out, err := s.doListStorageSources(ctx, user)
	return out, remoteError(err)
}

func (s remoteService) RetryExport(ctx context.Context, id string) (api.DataExport, error) {
	ctx, user, err := s.prepare(ctx, accessActive, true)
	if err != nil {
		return api.DataExport{}, err
	}
	if !validRemoteName(id) {
		return api.DataExport{}, invalidRemoteName()
	}
	out, err := s.doRetryExport(ctx, user, id)
	return out, remoteError(err)
}

func (s remoteService) CancelExport(ctx context.Context, id string) error {
	ctx, user, err := s.prepare(ctx, accessActive, true)
	if err != nil {
		return err
	}
	if err := s.requireDataStore(user); err != nil {
		return err
	}
	if !validRemoteName(id) {
		return invalidRemoteName()
	}
	export, err := s.findExport(ctx, user, id)
	if err != nil {
		return remoteError(err)
	}
	return remoteError(s.doCancelExport(ctx, user, export))
}

func validRemoteName(name string) bool {
	return name != "" && name != "." && name != ".." && !strings.ContainsAny(name, "/\\")
}

// invalidRemoteName is the one refusal every named MCP read and write returns, with the code
// the acceptance asks for instead of a bare message.
func invalidRemoteName() api.Error {
	return api.Error{Code: "INVALID_ARGUMENT", Message: "invalid resource name"}
}

func (s remoteService) BillingSummary(ctx context.Context, group string) (api.BillingSummary, error) {
	ctx, _, err := s.prepareGroup(ctx, accessPending, group)
	if err != nil {
		return *new(api.BillingSummary), err
	}

	if s.db == nil {
		return api.BillingSummary{}, denied("UNAVAILABLE", "persistent storage is unavailable")
	}
	out, err := s.doBillingSummary(ctx)
	return out, remoteError(err)
}

func (s remoteService) Cancel(ctx context.Context, name string) error {
	ctx, u, err := s.prepare(ctx, accessActive, true)
	if err != nil {
		return err
	}
	if !validRemoteName(name) {
		return invalidRemoteName()
	}

	err = s.doCancel(ctx, u, name, api.ExpectedJobUID(ctx))
	if err == nil && s.db != nil {
		s.auditWorkload(ctx, u, "DELETE", "jobs/"+name)
	}
	return remoteError(err)
}

func (s remoteService) CancelWorkflow(ctx context.Context, name string) error {
	ctx, u, err := s.prepare(ctx, accessActive, true)
	if err != nil {
		return err
	}
	if !validRemoteName(name) {
		return invalidRemoteName()
	}

	err = s.doCancelWorkflow(ctx, u, name)
	if err == nil && s.db != nil {
		s.auditWorkload(ctx, u, "POST", "workflows/"+name+"/terminate")
	}
	return remoteError(err)
}

func (s remoteService) CreateArtifact(ctx context.Context, req api.CreateArtifactRequest) (out api.Artifact, err error) {
	ctx, u, err := s.prepareArtifact(ctx)
	if err != nil {
		return *new(api.Artifact), err
	}

	out, err = s.doCreateArtifact(ctx, u, req)
	return out, remoteArtifactError(err)
}

func (s remoteService) CreateDevPod(ctx context.Context, req api.CreateDevPodRequest) (out api.DevPodInfo, err error) {
	ctx, u, err := s.prepare(ctx, accessActive, true)
	if err != nil {
		return *new(api.DevPodInfo), err
	}
	caller := ctx.Value(remoteCallerKey{}).(remoteCaller)

	out, err = s.doCreateDevPod(ctx, u, req, caller.gitToken, caller.gitUsername)
	if err == nil && s.db != nil {
		s.auditWorkload(ctx, u, "POST", "devpods")
	}
	return out, remoteError(err)
}

// ListGitCredentials exposes the tenant's Git host bindings. The metadata only names the
// binding; the plaintext token stays in the vault.
func (s remoteService) ListGitCredentials(ctx context.Context) ([]api.GitCredentialBinding, error) {
	ctx, u, err := s.prepare(ctx, accessActive, false)
	if err != nil {
		return nil, err
	}
	if err := s.requireDataStore(u); err != nil {
		return nil, err
	}
	out, err := s.db.GitCredentials(ctx, u.TenantID)
	return out, remoteError(err)
}

func (s remoteService) CreateVolume(ctx context.Context, req api.CreateVolumeRequest) (out api.VolumeInfo, err error) {
	ctx, u, err := s.prepare(ctx, accessActive, true)
	if err != nil {
		return *new(api.VolumeInfo), err
	}

	out, err = s.doCreateVolume(ctx, u, req)
	return out, remoteError(err)
}

func (s remoteService) Datasets(ctx context.Context, group string) ([]api.DatasetInfo, error) {
	ctx, _, err := s.prepareGroup(ctx, accessActiveNoEnsure, group)
	if err != nil {
		return *new([]api.DatasetInfo), err
	}

	out, err := s.doDatasets(ctx)
	return out, remoteError(err)
}

func (s remoteService) DeleteArtifact(ctx context.Context, id string) error {
	ctx, u, err := s.prepareArtifact(ctx)
	if err != nil {
		return err
	}
	if !validRemoteName(id) {
		return invalidRemoteName()
	}

	err = s.doDeleteArtifact(ctx, u, id)
	return remoteArtifactError(err)
}

func (s remoteService) UnpublishArtifact(ctx context.Context, id string) error {
	ctx, u, err := s.prepareArtifact(ctx)
	if err != nil {
		return err
	}
	if !validRemoteName(id) {
		return invalidRemoteName()
	}
	return remoteArtifactError(s.db.UnpublishArtifact(ctx, u.TenantID, id, u.Role == "admin"))
}

func (s remoteService) DeleteArtifactVersion(ctx context.Context, id string, version int) error {
	ctx, u, err := s.prepareArtifact(ctx)
	if err != nil {
		return err
	}
	if !validRemoteName(id) {
		return invalidRemoteName()
	}
	return remoteArtifactError(s.db.DeleteArtifactVersion(ctx, u.TenantID, id, version))
}

func (s remoteService) DeleteData(ctx context.Context, path string, recursive bool) error {
	ctx, u, err := s.prepare(ctx, accessActive, true)
	if err != nil {
		return err
	}

	err = s.doDeleteData(ctx, u, path, recursive)
	return remoteError(err)
}

func (s remoteService) DeleteDevPod(ctx context.Context, name, uid string) error {
	ctx, u, err := s.prepare(ctx, accessActive, true)
	if err != nil {
		return err
	}
	if !validRemoteName(name) {
		return invalidRemoteName()
	}

	err = s.doDeleteDevPod(ctx, u, name, uid)
	if err == nil && s.db != nil {
		s.auditWorkload(ctx, u, "DELETE", "devpods/"+name)
	}
	return remoteError(err)
}

func (s remoteService) DeleteVolume(ctx context.Context, name string) error {
	ctx, u, err := s.prepare(ctx, accessActive, true)
	if err != nil {
		return err
	}
	if !validRemoteName(name) {
		return invalidRemoteName()
	}

	err = s.doDeleteVolume(ctx, u, name)
	return remoteError(err)
}

func (s remoteService) DeleteWorkflow(ctx context.Context, name string) error {
	ctx, u, err := s.prepare(ctx, accessActive, true)
	if err != nil {
		return err
	}
	if !validRemoteName(name) {
		return invalidRemoteName()
	}

	err = s.doDeleteWorkflow(ctx, u, name)
	if err == nil && s.db != nil {
		s.auditWorkload(ctx, u, "DELETE", "workflows/"+name)
	}
	return remoteError(err)
}

func (s remoteService) Events(ctx context.Context, after int64, limit int) (out []api.PlatformEvent, err error) {
	ctx, u, err := s.prepare(ctx, accessPending, false)
	if err != nil {
		return *new([]api.PlatformEvent), err
	}
	if after < 0 {
		return nil, invalid("event cursor must be a non-negative integer")
	}
	if limit == 0 {
		limit = 100
	}
	if limit < 1 || limit > 500 {
		return nil, invalid("limit must be between 1 and 500")
	}

	if s.db == nil {
		return nil, denied("UNAVAILABLE", "persistent storage is unavailable")
	}
	out, err = s.doEvents(ctx, u, after, limit)
	return out, remoteError(err)
}

func (s remoteService) ExecDevPod(ctx context.Context, name string, input api.DevPodExecRequest) (out api.DevPodExecResult, err error) {
	ctx, u, err := s.prepare(ctx, accessActive, true)
	if err != nil {
		return *new(api.DevPodExecResult), err
	}
	if !validRemoteName(name) {
		return *new(api.DevPodExecResult), invalidRemoteName()
	}

	out, err = s.doExecDevPod(ctx, u, name, input)
	return out, remoteError(err)
}

func (s remoteService) ExportData(ctx context.Context, req api.ExportRequest) (out api.DataExport, err error) {
	ctx, u, err := s.prepare(ctx, accessActive, true)
	if err != nil {
		return *new(api.DataExport), err
	}

	out, err = s.doExportData(ctx, u, req)
	return out, remoteError(err)
}

func (s remoteService) Flavors(ctx context.Context) (out []api.FlavorInfo, err error) {
	ctx, u, err := s.prepare(ctx, accessActiveNoEnsure, false)
	if err != nil {
		return *new([]api.FlavorInfo), err
	}

	out, err = s.doFlavors(ctx, u)
	return out, remoteError(err)
}

func (s remoteService) GetDevPod(ctx context.Context, name string) (out api.DevPodInfo, err error) {
	ctx, u, err := s.prepare(ctx, accessActive, false)
	if err != nil {
		return *new(api.DevPodInfo), err
	}
	if !validRemoteName(name) {
		return *new(api.DevPodInfo), invalidRemoteName()
	}

	out, err = s.doGetDevPod(ctx, u, name)
	return out, remoteError(err)
}

func (s remoteService) GetJob(ctx context.Context, name string) (out api.JobInfo, err error) {
	ctx, u, err := s.prepare(ctx, accessActive, false)
	if err != nil {
		return *new(api.JobInfo), err
	}
	if !validRemoteName(name) {
		return *new(api.JobInfo), invalidRemoteName()
	}

	out, err = s.doGetJob(ctx, u, name)
	return out, remoteError(err)
}

func (s remoteService) WaitJob(ctx context.Context, name string, timeoutSeconds int) (api.JobInfo, error) {
	ctx, release := s.waitContext(ctx)
	defer release()
	ctx, u, err := s.prepare(ctx, accessActive, false)
	if err != nil {
		return api.JobInfo{}, err
	}
	if !validRemoteName(name) {
		return api.JobInfo{}, invalidRemoteName()
	}
	out, err := s.doWaitJob(ctx, u, name, time.Duration(timeoutSeconds)*time.Second)
	return out, remoteError(err)
}

func (s remoteService) GetWorkflow(ctx context.Context, name string) (out api.WorkflowInfo, err error) {
	ctx, u, err := s.prepare(ctx, accessActive, false)
	if err != nil {
		return *new(api.WorkflowInfo), err
	}
	if !validRemoteName(name) {
		return *new(api.WorkflowInfo), invalidRemoteName()
	}

	out, err = s.doGetWorkflow(ctx, u, name)
	return out, remoteError(err)
}

// waitContext binds a wait to the caller's request and the stream shutdown, which the SDK
// detaches from the tool call context.
func (s remoteService) waitContext(ctx context.Context) (context.Context, context.CancelFunc) {
	caller, _ := ctx.Value(remoteCallerKey{}).(remoteCaller)
	ctx, releaseRequest := cancelOn(ctx, caller.requestContext)
	ctx, releaseStream := cancelOn(ctx, s.streamShutdown)
	return ctx, func() {
		releaseRequest()
		releaseStream()
	}
}

func (s remoteService) WaitWorkflowWindow(ctx context.Context, name string, timeoutSeconds int) (api.WorkflowInfo, error) {
	timeout, err := api.MCPWaitTimeout(timeoutSeconds)
	if err != nil {
		return api.WorkflowInfo{}, err
	}
	ctx, release := s.waitContext(ctx)
	defer release()
	ctx, user, err := s.prepare(ctx, accessActive, false)
	if err != nil {
		return api.WorkflowInfo{}, err
	}
	if !validRemoteName(name) {
		return api.WorkflowInfo{}, invalidRemoteName()
	}
	workflow, err := s.doWaitWorkflow(ctx, user, name, api.ExpectedJobUID(ctx), timeout)
	return workflow, remoteError(err)
}

func (s remoteService) WaitDevPod(ctx context.Context, name, uid string, timeoutSeconds int) (api.DevPodInfo, error) {
	timeout, err := api.MCPWaitTimeout(timeoutSeconds)
	if err != nil {
		return api.DevPodInfo{}, err
	}
	ctx, release := s.waitContext(ctx)
	defer release()
	ctx, user, err := s.prepare(ctx, accessActive, false)
	if err != nil {
		return api.DevPodInfo{}, err
	}
	if !validRemoteName(name) {
		return api.DevPodInfo{}, invalidRemoteName()
	}
	info, err := s.doWaitDevPod(ctx, user, name, uid, timeout)
	return info, remoteError(err)
}

func (s remoteService) Groups(ctx context.Context) ([]api.GroupMembership, error) {
	ctx, user, err := s.prepare(ctx, accessPending, false)
	if err != nil {
		return nil, err
	}
	if s.db == nil {
		return nil, denied("UNAVAILABLE", "persistent storage is unavailable")
	}
	out, err := s.db.GroupsForTenant(ctx, user.TenantID)
	return out, remoteError(err)
}

func (s remoteService) Images(ctx context.Context) (out []api.ImageInfo, err error) {
	ctx, u, err := s.prepare(ctx, accessActiveNoEnsure, false)
	if err != nil {
		return *new([]api.ImageInfo), err
	}

	out, err = s.doImages(ctx, u)
	return out, remoteError(err)
}

// GetGroup reads one group with its roster. The REST checks repeat here: the caller must be an
// active group administrator, and the store re-checks the role under the group lock.
func (s remoteService) GetGroup(ctx context.Context, group string) (api.Group, error) {
	ctx, user, err := s.prepare(ctx, accessPending, false)
	if err != nil {
		return api.Group{}, err
	}
	if err := requireGroupAdmin(user); err != nil {
		return api.Group{}, err
	}
	if s.db == nil {
		return api.Group{}, denied("UNAVAILABLE", "persistent storage is unavailable")
	}
	out, err := s.db.Group(ctx, user, group)
	if errors.Is(err, sql.ErrNoRows) {
		return api.Group{}, denied("NOT_FOUND", "group or member not found")
	}
	return out, remoteError(err)
}

// LookupGroupMembers finds active tenants by username for a group administrator adding a
// member. A missing or empty search is refused here, matching the REST route.
func (s remoteService) LookupGroupMembers(ctx context.Context, group, q string) ([]api.GroupMemberCandidate, error) {
	ctx, user, err := s.prepare(ctx, accessPending, false)
	if err != nil {
		return nil, err
	}
	if err := requireGroupAdmin(user); err != nil {
		return nil, err
	}
	if s.db == nil {
		return nil, denied("UNAVAILABLE", "persistent storage is unavailable")
	}
	if strings.TrimSpace(q) == "" {
		return nil, denied("INVALID_ARGUMENT", "q is required")
	}
	out, err := s.db.MemberLookup(ctx, user, group, q, 10)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, denied("NOT_FOUND", "group or member not found")
	}
	return out, remoteError(err)
}

func (s remoteService) SetGroupMember(ctx context.Context, group, tenant, role string) error {
	ctx, user, err := s.prepare(ctx, accessActive, false)
	if err != nil {
		return err
	}
	if err := requireGroupAdmin(user); err != nil {
		return err
	}
	if s.db == nil {
		return denied("UNAVAILABLE", "persistent storage is unavailable")
	}
	if role != "admin" && role != "member" {
		return denied("INVALID_ARGUMENT", "role must be admin or member")
	}
	err = s.db.SetGroupMember(ctx, user, group, tenant, role)
	if errors.Is(err, sql.ErrNoRows) {
		return denied("NOT_FOUND", "group or member not found")
	}
	return remoteError(err)
}

func (s remoteService) RemoveGroupMember(ctx context.Context, group, tenant string) error {
	ctx, user, err := s.prepare(ctx, accessActive, false)
	if err != nil {
		return err
	}
	if err := requireGroupAdmin(user); err != nil {
		return err
	}
	if s.db == nil {
		return denied("UNAVAILABLE", "persistent storage is unavailable")
	}
	err = s.db.RemoveGroupMember(ctx, user, group, tenant)
	if errors.Is(err, sql.ErrNoRows) {
		return denied("NOT_FOUND", "group or member not found")
	}
	return remoteError(err)
}

func (s remoteService) Jobs(ctx context.Context, options api.JobListOptions) (out []api.JobInfo, err error) {
	ctx, u, err := s.prepare(ctx, accessActive, false)
	if err != nil {
		return *new([]api.JobInfo), err
	}
	out, err = s.doJobs(ctx, u, options)
	return out, remoteError(err)
}

func (s remoteService) ListArtifacts(ctx context.Context, opt api.ArtifactListOptions, group string) (out api.ArtifactPage, err error) {
	ctx, u, err := s.prepareGroup(ctx, accessActive, group)
	if err != nil {
		return api.ArtifactPage{}, err
	}

	out, err = s.doListArtifacts(ctx, u, opt)
	return out, remoteArtifactError(err)
}

func (s remoteService) UpdateArtifact(ctx context.Context, id string, req api.ArtifactPatch) (out api.Artifact, err error) {
	ctx, u, err := s.prepareArtifact(ctx)
	if err != nil {
		return api.Artifact{}, err
	}
	if !validRemoteName(id) {
		return api.Artifact{}, invalidRemoteName()
	}

	out, err = s.doUpdateArtifact(ctx, u, id, req)
	return out, remoteArtifactError(err)
}

func (s remoteService) ListData(ctx context.Context, prefix string, recursive bool) (out api.DataListing, err error) {
	ctx, u, err := s.prepare(ctx, accessActive, false)
	if err != nil {
		return *new(api.DataListing), err
	}

	out, err = s.doListData(ctx, u, prefix, recursive)
	return out, remoteError(err)
}

func (s remoteService) ListDevPods(ctx context.Context) (out []api.DevPodInfo, err error) {
	ctx, u, err := s.prepare(ctx, accessActive, false)
	if err != nil {
		return *new([]api.DevPodInfo), err
	}

	out, err = s.doListDevPods(ctx, u)
	return out, remoteError(err)
}

func (s remoteService) ListExports(ctx context.Context) (out []api.DataExport, err error) {
	ctx, u, err := s.prepare(ctx, accessActive, false)
	if err != nil {
		return *new([]api.DataExport), err
	}

	out, err = s.doListExports(ctx, u)
	return out, remoteError(err)
}

func (s remoteService) ListSecrets(ctx context.Context) (out []api.SecretInfo, err error) {
	ctx, u, err := s.prepare(ctx, accessActive, false)
	if err != nil {
		return *new([]api.SecretInfo), err
	}

	out, err = s.doListSecrets(ctx, u)
	return out, remoteError(err)
}

func (s remoteService) ListVolumes(ctx context.Context) (out []api.VolumeInfo, err error) {
	ctx, u, err := s.prepare(ctx, accessActive, false)
	if err != nil {
		return *new([]api.VolumeInfo), err
	}

	out, err = s.doListVolumes(ctx, u)
	return out, remoteError(err)
}

// StorageClasses lists what a volume may use, straight from the configuration.
func (s remoteService) StorageClasses(ctx context.Context) ([]config.StorageClass, error) {
	if _, _, err := s.prepare(ctx, accessActiveNoEnsure, false); err != nil {
		return nil, err
	}
	classes := s.cfg.Tenant.StorageClasses
	if classes == nil {
		classes = []config.StorageClass{}
	}
	return classes, nil
}

func (s remoteService) ListWorkflows(ctx context.Context) (out []api.WorkflowInfo, err error) {
	ctx, u, err := s.prepare(ctx, accessActive, false)
	if err != nil {
		return *new([]api.WorkflowInfo), err
	}

	out, err = s.doListWorkflows(ctx, u)
	return out, remoteError(err)
}

func (s remoteService) Logs(ctx context.Context, name, pod string, tail int, follow bool, w io.Writer) error {
	ctx, u, err := s.prepare(ctx, accessActive, false)
	if err != nil {
		return err
	}
	if !validRemoteName(name) {
		return invalidRemoteName()
	}
	if tail < 0 {
		return invalid("tail_lines must be a non-negative integer")
	}
	pods, source, err := s.resolveJobLogs(ctx, u, name, url.Values{"pod": {pod}, "uid": {api.ExpectedJobUID(ctx)}, "group": {api.JobLogGroup(ctx)}})
	if err != nil {
		return remoteError(err)
	}

	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	err = proxy.CopyRecentLogs(ctx, w, source, u.Namespace, pods, proxy.DevContainer, int64(tail))
	return remoteError(err)
}

func (s remoteService) PublishArtifact(ctx context.Context, id string, req api.PublishArtifactRequest) (out api.ArtifactVersion, err error) {
	ctx, u, err := s.prepareArtifact(ctx)
	if err != nil {
		return *new(api.ArtifactVersion), err
	}
	if !validRemoteName(id) {
		return *new(api.ArtifactVersion), invalidRemoteName()
	}

	out, err = s.doPublishArtifact(ctx, u, id, req)
	return out, remoteArtifactError(err)
}

func (s remoteService) Quota(ctx context.Context, group string) (out api.QuotaResponse, err error) {
	ctx, u, err := s.prepareGroup(ctx, accessActive, group)
	if err != nil {
		return *new(api.QuotaResponse), err
	}

	out, err = s.doQuota(ctx, u)
	return out, remoteError(err)
}

func (s remoteService) ResizeVolume(ctx context.Context, name string, req api.ResizeVolumeRequest) (out api.VolumeInfo, err error) {
	ctx, u, err := s.prepare(ctx, accessActive, true)
	if err != nil {
		return *new(api.VolumeInfo), err
	}
	if !validRemoteName(name) {
		return *new(api.VolumeInfo), invalidRemoteName()
	}

	out, err = s.doResizeVolume(ctx, u, name, req)
	return out, remoteError(err)
}

// SetDefaultGroup selects the caller's default group. A group the caller does not belong to
// reads as missing, the same as over HTTP.
func (s remoteService) SetDefaultGroup(ctx context.Context, group string) error {
	ctx, user, err := s.prepare(ctx, accessPending, false)
	if err != nil {
		return err
	}
	if s.db == nil {
		return denied("UNAVAILABLE", "persistent storage is unavailable")
	}
	if err := s.db.SetDefaultGroup(ctx, user.TenantID, group); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return denied("NOT_FOUND", "group not found")
		}
		return remoteError(err)
	}
	return nil
}

func (s remoteService) StartDevPod(ctx context.Context, name string) (out api.DevPodInfo, err error) {
	ctx, u, err := s.prepare(ctx, accessActive, true)
	if err != nil {
		return *new(api.DevPodInfo), err
	}
	if !validRemoteName(name) {
		return *new(api.DevPodInfo), invalidRemoteName()
	}

	out, err = s.doStartDevPod(ctx, u, name)
	if err == nil && s.db != nil {
		s.auditWorkload(ctx, u, "POST", "devpods/"+name+"/start")
	}
	return out, remoteError(err)
}

func (s remoteService) StopDevPod(ctx context.Context, name string) (out api.DevPodInfo, err error) {
	ctx, u, err := s.prepare(ctx, accessActive, true)
	if err != nil {
		return *new(api.DevPodInfo), err
	}
	if !validRemoteName(name) {
		return *new(api.DevPodInfo), invalidRemoteName()
	}

	out, err = s.doStopDevPod(ctx, u, name)
	if err == nil && s.db != nil {
		s.auditWorkload(ctx, u, "POST", "devpods/"+name+"/stop")
	}
	return out, remoteError(err)
}

func (s remoteService) Submit(ctx context.Context, req api.SubmitJobRequest) (out api.JobInfo, err error) {
	ctx, u, err := s.prepare(ctx, accessActive, true)
	if err != nil {
		return *new(api.JobInfo), err
	}
	caller := ctx.Value(remoteCallerKey{}).(remoteCaller)

	out, err = s.doSubmit(ctx, u, req, caller.gitToken, caller.gitUsername)
	if err == nil && s.db != nil {
		s.auditWorkload(ctx, u, "POST", "jobs")
	}
	return out, remoteError(err)
}

func (s remoteService) SubmitWorkflow(ctx context.Context, req api.SubmitWorkflowRequest) (out api.WorkflowInfo, err error) {
	ctx, u, err := s.prepare(ctx, accessActive, true)
	if err != nil {
		return *new(api.WorkflowInfo), err
	}
	caller := ctx.Value(remoteCallerKey{}).(remoteCaller)

	out, err = s.doSubmitWorkflow(ctx, u, req, caller.gitToken, caller.gitUsername)
	if err == nil && s.db != nil {
		s.auditWorkload(ctx, u, "POST", "workflows")
	}
	return out, remoteError(err)
}

func (s remoteService) UpdateDevPod(ctx context.Context, name string, req api.UpdateDevPodRequest) (out api.DevPodInfo, err error) {
	ctx, u, err := s.prepare(ctx, accessActive, true)
	if err != nil {
		return *new(api.DevPodInfo), err
	}
	if !validRemoteName(name) {
		return *new(api.DevPodInfo), invalidRemoteName()
	}

	out, err = s.doUpdateDevPod(ctx, u, name, req)
	if err == nil && s.db != nil {
		s.auditWorkload(ctx, u, "PATCH", "devpods/"+name)
	}
	return out, remoteError(err)
}

func (s remoteService) Usage(ctx context.Context, group string) (out api.UsageSummary, err error) {
	ctx, u, err := s.prepareGroup(ctx, accessActive, group)
	if err != nil {
		return *new(api.UsageSummary), err
	}

	out, err = s.doUsage(ctx, u)
	return out, remoteError(err)
}

func (s remoteService) DevPodLogExcerpt(ctx context.Context, name string, tail int, w io.Writer) error {
	ctx, u, err := s.prepare(ctx, accessActive, false)
	if err != nil {
		return err
	}
	if !validRemoteName(name) {
		return invalidRemoteName()
	}
	if tail < 0 {
		return invalid("tail_lines must be a non-negative integer")
	}
	pods, err := s.jobs.DevPods.DevPodLogPods(ctx, u.Namespace, name)
	if err != nil {
		return remoteError(err)
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	return remoteError(proxy.CopyRecentLogs(ctx, w, s.logs, u.Namespace, pods, proxy.DevContainer, int64(tail)))
}

func (s remoteService) WorkflowLogs(ctx context.Context, name, node string, tail int, follow bool, w io.Writer) error {
	ctx, u, err := s.prepare(ctx, accessActive, false)
	if err != nil {
		return err
	}
	if !validRemoteName(name) {
		return invalidRemoteName()
	}
	if tail < 0 {
		return invalid("tail_lines must be a non-negative integer")
	}
	pods, err := s.workflowLogPods(ctx, u, name, node)
	if err != nil {
		return remoteError(err)
	}

	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	err = proxy.CopyRecentLogs(ctx, w, s.logs, u.Namespace, pods, "main", int64(tail))
	return remoteError(err)
}
