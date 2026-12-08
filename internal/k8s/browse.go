package k8s

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/storage"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/tenant"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	"github.com/google/uuid"
	batch "k8s.io/api/batch/v1"
	core "k8s.io/api/core/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
)

func (m *Transfers) BrowseArtifact(ctx context.Context, ns string, v api.ArtifactVersion, p string, preview bool, offset int) (api.BrowseResult, error) {
	claim, base, err := m.artifactScope(ctx, ns, v)
	if err != nil {
		return api.BrowseResult{}, err
	}
	return m.browse(ctx, ns, claim, base, p, preview, offset)
}

func (m *Transfers) BrowseRun(ctx context.Context, ns, dir, p string, preview bool, offset int) (api.BrowseResult, error) {
	claim, base, err := m.runScope(ctx, ns, dir)
	if err != nil {
		return api.BrowseResult{}, err
	}
	return m.browse(ctx, ns, claim, base, p, preview, offset)
}

// StreamArtifact opens a download stream for one file of an artifact version: the claim the
// browse path reads, mounted read-only into a helper Job.
func (m *Transfers) StreamArtifact(ctx context.Context, ns string, v api.ArtifactVersion, p string) (*storage.DumpStream, func(), error) {
	claim, base, err := m.artifactScope(ctx, ns, v)
	if err != nil {
		return nil, nil, err
	}
	return m.stream(ctx, ns, claim, base, p)
}

// StreamRun opens a download stream for one file of a job's retained run directory.
func (m *Transfers) StreamRun(ctx context.Context, ns, dir, p string) (*storage.DumpStream, func(), error) {
	claim, base, err := m.runScope(ctx, ns, dir)
	if err != nil {
		return nil, nil, err
	}
	return m.stream(ctx, ns, claim, base, p)
}

// artifactScope names the read-only claim and the base directory inside it that hold a
// version's files.
func (m *Transfers) artifactScope(ctx context.Context, ns string, v api.ArtifactVersion) (string, string, error) {
	if strings.HasPrefix(v.ID, "static-") {
		for _, d := range m.cfg.GroupDatasets(config.Group(ctx)) {
			if v.ID == "static-"+d.Name+"-v1" {
				return d.PVCName, ".", nil
			}
		}
	}
	if v.Status == "approved" {
		return tenant.PublicArtifactsRO, artifactPath(v.Type, v.Owner, v.Name, v.Version), nil
	}
	if v.Status == "private" || v.Status == "pending_approval" || v.Status == "rejected" || v.Status == "failed" {
		return tenant.PrivateArtifacts, privateArtifactPath(v), nil
	}
	return "", "", api.Error{Code: "NOT_FOUND", Message: "artifact version is unavailable"}
}

func (m *Transfers) runScope(ctx context.Context, ns, dir string) (string, string, error) {
	source, err := m.WorkspaceSource(ctx, ns, dir)
	if err != nil {
		return "", "", err
	}
	return m.cfg.Tenant.Workspace.Name, strings.TrimPrefix(source, "workspace:"), nil
}

func (m *Transfers) browse(ctx context.Context, ns, claim, base, p string, preview bool, offset int) (api.BrowseResult, error) {
	var out api.BrowseResult
	if err := storage.ValidateBrowse(p, preview, offset); err != nil {
		return out, err
	}
	err := m.readWorkspaceOutput(ctx, ns, claim, []string{"browse", "/source", base, p, strconv.FormatBool(preview), strconv.Itoa(offset)}, storage.BrowseOutputLimit, &out)
	if err == nil && out.Error != nil {
		err = *out.Error
	}
	return out, err
}

// stream runs the dump helper against one claim and returns its log stream with the header
// line parsed off. The returned cleanup closes the stream and deletes the helper Job; every
// error path cleans up before returning. The Job's own 1800 s deadline bounds a stalled
// download — the browse budget's 20 s override stays off so a large file can stream.
func (m *Transfers) stream(ctx context.Context, ns, claim, base, p string) (*storage.DumpStream, func(), error) {
	if err := storage.ValidateBrowse(p, false, 0); err != nil {
		return nil, nil, err
	}
	name := "browse-" + uuid.NewString()
	spec := m.artifactJob(ns, name, []string{"dump", "/source", base, p},
		artifactClaim{name: "source", claim: claim, mount: "/source", readOnly: true})
	jobs := m.client.BatchV1().Jobs(ns)
	job, err := jobs.Create(ctx, spec, meta.CreateOptions{})
	if err != nil {
		return nil, nil, api.Error{Code: "UNAVAILABLE", Message: "could not read output volume"}
	}
	cleanup := func() {
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer cancel()
		_ = jobs.Delete(cleanupCtx, name, meta.DeleteOptions{Preconditions: &meta.Preconditions{UID: &job.UID}, PropagationPolicy: ptr.To(meta.DeletePropagationBackground)})
	}
	unavailable := func() (*storage.DumpStream, func(), error) {
		cleanup()
		return nil, nil, api.Error{Code: "UNAVAILABLE", Message: "could not read output volume"}
	}
	pods := m.client.CoreV1().Pods(ns)
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		list, err := pods.List(ctx, meta.ListOptions{LabelSelector: "batch.kubernetes.io/job-name=" + name})
		if err != nil {
			return unavailable()
		}
		for _, pod := range list.Items {
			if !meta.IsControlledBy(&pod, job) {
				continue
			}
			log, err := pods.GetLogs(pod.Name, &core.PodLogOptions{Container: "transfer", Follow: true}).Stream(ctx)
			if err != nil {
				if pod.Status.Phase == "" || pod.Status.Phase == core.PodPending {
					continue // the transfer container has not started; keep waiting
				}
				return unavailable()
			}
			out, err := parseDump(log)
			if err != nil {
				cleanup()
				return nil, nil, err
			}
			return out, func() { log.Close(); cleanup() }, nil
		}
		// The Job controller deletes a finished Job's active pods, so an empty list says
		// nothing: without this check a download whose helper Job died unscheduled spins here
		// forever and pins a browse slot past the Job's own deadline. A pod that is merely
		// waiting (Kueue admission, image pull, a mount retry) still waits as today, because
		// only a terminal Job condition ends the wait.
		current, err := jobs.Get(ctx, name, meta.GetOptions{})
		if err != nil {
			return unavailable()
		}
		for _, c := range current.Status.Conditions {
			if (c.Type == batch.JobComplete || c.Type == batch.JobFailed) && c.Status == core.ConditionTrue {
				return unavailable()
			}
		}
		select {
		case <-ctx.Done():
			return unavailable()
		case <-ticker.C:
		}
	}
}

// parseDump consumes a dump stream's header line and answers the bytes that follow it. A
// refusal line ends the download with the helper's error; anything else unparseable means the
// helper never got to its header.
func parseDump(log io.ReadCloser) (*storage.DumpStream, error) {
	reader := bufio.NewReader(log)
	line, err := reader.ReadBytes('\n')
	if err != nil {
		log.Close()
		return nil, api.Error{Code: "UNAVAILABLE", Message: "could not read output volume"}
	}
	var header storage.DumpHeader
	if json.Unmarshal(line, &header) != nil || header.Error != nil {
		log.Close()
		if header.Error != nil {
			return nil, *header.Error
		}
		return nil, api.Error{Code: "UNAVAILABLE", Message: "could not read output volume"}
	}
	return &storage.DumpStream{Size: header.Size, Body: reader}, nil
}

func (m *Transfers) CollectJobMetrics(ctx context.Context, ns, dir string, cursors map[string]storage.MetricCursor, allowance int) (storage.MetricBatch, error) {
	var out storage.MetricBatch
	source, err := m.WorkspaceSource(ctx, ns, dir)
	if err != nil {
		return out, err
	}
	raw, err := json.Marshal(cursors)
	if err != nil {
		return out, err
	}
	args := []string{"scan-job-metrics", "/source", strings.TrimPrefix(source, "workspace:"), strconv.Itoa(allowance)}
	encoded := base64.RawStdEncoding.EncodeToString(raw)
	for len(encoded) > 0 {
		n := min(len(encoded), 32<<10)
		args = append(args, encoded[:n])
		encoded = encoded[n:]
	}
	err = m.readWorkspaceOutput(ctx, ns, m.cfg.Tenant.Workspace.Name, args, storage.MetricOutputLimit, &out)
	return out, err
}

func (m *Transfers) readWorkspaceOutput(ctx context.Context, ns, claim string, args []string, limit int, out any) error {
	for i, arg := range args {
		args[i] = strings.ReplaceAll(arg, "$", "$$")
	}
	name := "browse-" + uuid.NewString()
	spec := m.artifactJob(ns, name, args,
		artifactClaim{name: "source", claim: claim, mount: "/source", readOnly: true})
	spec.Spec.ActiveDeadlineSeconds = ptr.To(int64(20))
	spec.Spec.TTLSecondsAfterFinished = ptr.To(int32(60))
	jobs := m.client.BatchV1().Jobs(ns)
	job, err := jobs.Create(ctx, spec, meta.CreateOptions{})
	unavailable := api.Error{Code: "UNAVAILABLE", Message: "could not read output volume"}
	if err != nil {
		return unavailable
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer cancel()
		_ = jobs.Delete(cleanup, name, meta.DeleteOptions{Preconditions: &meta.Preconditions{UID: &job.UID}, PropagationPolicy: ptr.To(meta.DeletePropagationBackground)})
	}()
	pods := m.client.CoreV1().Pods(ns)
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		list, err := pods.List(ctx, meta.ListOptions{LabelSelector: "batch.kubernetes.io/job-name=" + name})
		if err != nil {
			return unavailable
		}
		for _, pod := range list.Items {
			if !meta.IsControlledBy(&pod, job) {
				continue
			}
			if pod.Status.Phase == core.PodFailed {
				return unavailable
			}
			if pod.Status.Phase != core.PodSucceeded {
				continue
			}
			log, err := pods.GetLogs(pod.Name, &core.PodLogOptions{Container: "transfer", LimitBytes: ptr.To(int64(limit + 1))}).Stream(ctx)
			if err != nil {
				return unavailable
			}
			data, err := io.ReadAll(io.LimitReader(log, int64(limit+1)))
			log.Close()
			if err != nil || len(data) > limit || json.Unmarshal(data, out) != nil {
				return unavailable
			}
			return nil
		}
		select {
		case <-ctx.Done():
			return unavailable
		case <-ticker.C:
		}
	}
}
