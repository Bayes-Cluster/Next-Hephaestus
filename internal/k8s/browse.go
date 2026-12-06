package k8s

import (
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
	core "k8s.io/api/core/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
)

func (m *Transfers) BrowseArtifact(ctx context.Context, ns string, v api.ArtifactVersion, p string, preview bool, offset int) (api.BrowseResult, error) {
	if strings.HasPrefix(v.ID, "static-") {
		for _, d := range m.cfg.GroupDatasets(config.Group(ctx)) {
			if v.ID == "static-"+d.Name+"-v1" {
				return m.browse(ctx, ns, d.PVCName, ".", p, preview, offset)
			}
		}
	}
	if v.Status == "approved" {
		return m.browse(ctx, ns, tenant.PublicArtifactsRO, artifactPath(v.Type, v.Owner, v.Name, v.Version), p, preview, offset)
	}
	if v.Status == "private" || v.Status == "pending_approval" || v.Status == "rejected" || v.Status == "failed" {
		return m.browse(ctx, ns, tenant.PrivateArtifacts, privateArtifactPath(v), p, preview, offset)
	}
	return api.BrowseResult{}, api.Error{Code: "NOT_FOUND", Message: "artifact version is unavailable"}
}

func (m *Transfers) BrowseRun(ctx context.Context, ns, dir, p string, preview bool, offset int) (api.BrowseResult, error) {
	source, err := m.WorkspaceSource(ctx, ns, dir)
	if err != nil {
		return api.BrowseResult{}, err
	}
	return m.browse(ctx, ns, m.cfg.Tenant.Workspace.Name, strings.TrimPrefix(source, "workspace:"), p, preview, offset)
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
