package k8s

import (
	"archive/tar"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"path"
	"strings"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/storage"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	"github.com/google/uuid"
	batch "k8s.io/api/batch/v1"
	core "k8s.io/api/core/v1"
	apie "k8s.io/apimachinery/pkg/api/errors"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/remotecommand"
	"k8s.io/utils/ptr"
)

func (m *Manager) AddExport(ctx context.Context, u api.UserInfo, req api.ExportRequest) (api.DataExport, error) {
	defer m.lockTenantStorage(u.Namespace, false)()
	now := time.Now().UTC().Truncate(time.Second)
	v := api.DataExport{ID: uuid.NewString(), TenantID: u.TenantID, Destination: req.To, Status: "pending", CreatedAt: now, UpdatedAt: now}
	var source string
	switch {
	case strings.HasPrefix(req.From, "workspace:/"):
		v.SourceType, v.SourceName = "workspace", m.cfg.Tenant.Workspace.Name
		source = strings.TrimPrefix(req.From, "workspace:/")
	case strings.HasPrefix(req.From, "vol:"):
		name, p, ok := strings.Cut(strings.TrimPrefix(req.From, "vol:"), ":/")
		if !ok {
			return v, invalid("expected vol:<name>:/path")
		}
		v.SourceType, v.SourceName, source = "volume", name, p
	default:
		return v, invalid("export source must be workspace:/path or vol:<name>:/path")
	}
	var err error
	v.SourcePath, err = storage.Relative(source)
	if err != nil {
		return v, err
	}
	claim, err := m.exportClaim(ctx, u.Namespace, v)
	if err != nil {
		return v, err
	}
	v.SourceUID = string(claim.UID)
	if _, _, _, err = m.exportDestination(ctx, u.Namespace, v); err != nil {
		return v, err
	}
	return v, m.dataStore.AddExport(ctx, v)
}

func (m *Manager) exportClaim(ctx context.Context, ns string, v api.DataExport) (*core.PersistentVolumeClaim, error) {
	if v.SourceType == "volume" {
		return m.userClaim(ctx, ns, v.SourceName)
	}
	if v.SourceType != "workspace" || v.SourceName != m.cfg.Tenant.Workspace.Name {
		return nil, errors.New("workspace claim changed")
	}
	return m.client.CoreV1().PersistentVolumeClaims(ns).Get(ctx, v.SourceName, meta.GetOptions{})
}

func (m *Manager) exportDestination(ctx context.Context, ns string, v api.DataExport) (destination string, external bool, env []core.EnvVar, err error) {
	if target, ok := strings.CutPrefix(v.Destination, "ext-s3://"); ok {
		spec, env, err := m.externalTransfer(ctx, v.TenantID, ns, target)
		return spec, true, env, err
	}
	target, ok := strings.CutPrefix(v.Destination, "s3://")
	if !ok {
		return "", false, nil, invalid("export destination must use s3:// or ext-s3://")
	}
	if m.objectStorage == nil {
		return "", false, nil, invalid("platform object storage is disabled")
	}
	target, err = storage.Relative(target)
	if target == "" || target == "tenants" || strings.HasPrefix(target, "tenants/") {
		return "", false, nil, invalid("export destination requires a tenant-relative prefix")
	}
	return target, false, nil, err
}

func (m *Manager) RunExports(ctx context.Context, restConfig *rest.Config) {
	for ctx.Err() == nil {
		v, err := m.dataStore.ClaimExport(ctx, time.Now(), 2*time.Minute)
		if err == nil {
			m.runExport(ctx, restConfig, v)
			continue
		}
		if !errors.Is(err, sql.ErrNoRows) && ctx.Err() == nil {
			slog.Warn("claim data export failed", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(3 * time.Second):
		}
	}
}

func (m *Manager) runExport(ctx context.Context, restConfig *rest.Config, v api.DataExport) {
	attempt, stop := context.WithTimeout(ctx, 90*time.Minute)
	defer stop()
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(20 * time.Second)
		defer ticker.Stop()
		for attempt.Err() == nil {
			select {
			case <-attempt.Done():
				return
			case <-ticker.C:
				renew, cancel := context.WithTimeout(attempt, 10*time.Second)
				ok, err := m.dataStore.UpdateExport(renew, v)
				cancel()
				if err != nil || !ok {
					stop()
					return
				}
			}
		}
	}()
	usage, err := m.transferExport(attempt, restConfig, v)
	deadline := errors.Is(attempt.Err(), context.DeadlineExceeded)
	leaseLost := attempt.Err() == context.Canceled
	stop()
	<-done
	if ctx.Err() != nil || leaseLost {
		return
	}
	v.Status = "succeeded"
	if err != nil || deadline {
		v.Status = "failed"
		if deadline {
			v.ErrorMessage = "export attempt timed out"
		} else {
			v.ErrorMessage = err.Error()
		}
	}
	v.ObjectCount, v.BytesTransferred = usage.ObjectCount, usage.TotalBytes
	complete, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if _, err := m.dataStore.UpdateExport(complete, v); err != nil {
		slog.Warn("record export status failed", "id", v.ID, "error", err)
	}
}

func (m *Manager) transferExport(ctx context.Context, restConfig *rest.Config, v api.DataExport) (api.DataUsage, error) {
	tenant, err := m.dataStore.Tenant(ctx, v.TenantID)
	if err != nil || tenant.Status != "active" {
		return api.DataUsage{}, errors.New("export tenant is unavailable")
	}
	ns := tenant.Namespace
	if !m.hasExportClaim(ctx, ns, v) {
		return api.DataUsage{}, errors.New("export source PVC is unavailable or was replaced")
	}
	destination, external, env, err := m.exportDestination(ctx, ns, v)
	if err != nil {
		return api.DataUsage{}, err
	}
	jobs := m.client.BatchV1().Jobs(ns)
	if v.Attempts > 1 {
		previous := exportJobName(v.ID, v.Attempts-1)
		err := jobs.Delete(ctx, previous, meta.DeleteOptions{PropagationPolicy: ptr.To(meta.DeletePropagationForeground)})
		if err != nil && !apie.IsNotFound(err) {
			return api.DataUsage{}, errors.New("retire previous export helper failed")
		}
		for err == nil {
			select {
			case <-ctx.Done():
				return api.DataUsage{}, ctx.Err()
			case <-time.After(time.Second):
			}
			_, err = jobs.Get(ctx, previous, meta.GetOptions{})
		}
		if !apie.IsNotFound(err) {
			return api.DataUsage{}, errors.New("check previous export helper failed")
		}
	}
	name := exportJobName(v.ID, v.Attempts)
	job := &batch.Job{ObjectMeta: meta.ObjectMeta{Name: name, Namespace: ns}, Spec: batch.JobSpec{
		BackoffLimit: ptr.To(int32(0)), ActiveDeadlineSeconds: ptr.To(int64(5400)), TTLSecondsAfterFinished: ptr.To(int32(60)),
		Template: core.PodTemplateSpec{Spec: core.PodSpec{
			AutomountServiceAccountToken: ptr.To(false), EnableServiceLinks: ptr.To(false), RestartPolicy: core.RestartPolicyNever,
			Containers: []core.Container{{Name: "export", Image: m.syncImage, Command: []string{syncBinary, "storage-helper", "wait"},
				Env: env, SecurityContext: syncSecurity(), VolumeMounts: []core.VolumeMount{{Name: "source", MountPath: "/export", ReadOnly: true}}}},
			Volumes: []core.Volume{{Name: "source", VolumeSource: core.VolumeSource{PersistentVolumeClaim: &core.PersistentVolumeClaimVolumeSource{
				ClaimName: v.SourceName, ReadOnly: true,
			}}}},
		}},
	}}
	err = m.dataStore.WithTenantStorageLock(ctx, ns, func() error {
		defer m.lockTenantStorage(ns, false)()
		if !m.hasExportClaim(ctx, ns, v) {
			return errors.New("export source PVC is unavailable or was replaced")
		}
		created, err := jobs.Create(ctx, job, meta.CreateOptions{})
		if err != nil {
			return fmt.Errorf("create export helper job: %w", err)
		}
		job = created
		return nil
	})
	if err != nil {
		return api.DataUsage{}, err
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		_ = jobs.Delete(cleanup, name, meta.DeleteOptions{Preconditions: &meta.Preconditions{UID: &job.UID}, PropagationPolicy: ptr.To(meta.DeletePropagationForeground)})
	}()
	pod, err := m.exportPod(ctx, ns, name, job)
	if err != nil {
		return api.DataUsage{}, err
	}
	if !m.hasExportClaim(ctx, ns, v) {
		return api.DataUsage{}, errors.New("export source PVC is unavailable or was replaced")
	}
	sourceArg := v.SourcePath
	if sourceArg == "" {
		sourceArg = "."
	}
	command := []string{syncBinary, "storage-helper", "archive", sourceArg}
	if external {
		command = []string{syncBinary, "storage-helper", "export-external", destination, sourceArg}
	}
	address := m.client.CoreV1().RESTClient().Post().Namespace(ns).Resource("pods").Name(pod).SubResource("exec").
		VersionedParams(&core.PodExecOptions{Container: "export", Command: command, Stdout: true, Stderr: true}, scheme.ParameterCodec).URL()
	executor, err := remotecommand.NewSPDYExecutor(restConfig, http.MethodPost, address)
	if err != nil {
		return api.DataUsage{}, errors.New("initialize export stream failed")
	}
	if external {
		var result bytes.Buffer
		execErr := executor.StreamWithContext(ctx, remotecommand.StreamOptions{Stdout: &result, Stderr: io.Discard})
		var usage api.DataUsage
		if err := json.Unmarshal(result.Bytes(), &usage); err != nil || execErr != nil {
			return usage, errors.New("external S3 export failed")
		}
		return usage, nil
	}
	reader, writer := io.Pipe()
	defer reader.Close()
	stream, cancel := context.WithCancel(ctx)
	defer cancel()
	finished := make(chan error, 1)
	go func() {
		err := executor.StreamWithContext(stream, remotecommand.StreamOptions{Stdout: writer, Stderr: io.Discard})
		writer.CloseWithError(err)
		finished <- err
	}()
	usage, err := m.uploadArchive(ctx, reader, v.TenantID, destination)
	reader.Close()
	if err != nil {
		cancel()
	}
	execErr := <-finished
	if err != nil || execErr != nil {
		slog.Warn("platform export transfer failed", "id", v.ID, "upload_err", err, "exec_err", execErr)
		return usage, errors.New("PVC read or platform S3 upload failed")
	}
	return usage, nil
}

func (m *Manager) hasExportClaim(ctx context.Context, namespace string, export api.DataExport) bool {
	claim, err := m.exportClaim(ctx, namespace, export)
	return err == nil && claim.DeletionTimestamp == nil && string(claim.UID) == export.SourceUID
}

func exportJobName(id string, attempt int) string {
	return fmt.Sprintf("heph-export-%s-%d", id, attempt)
}

func (m *Manager) exportPod(ctx context.Context, ns, name string, job *batch.Job) (string, error) {
	for {
		pods, err := m.client.CoreV1().Pods(ns).List(ctx, meta.ListOptions{LabelSelector: "batch.kubernetes.io/job-name=" + name})
		if err != nil {
			return "", errors.New("list export helper pods failed")
		}
		for _, pod := range pods.Items {
			if !meta.IsControlledBy(&pod, job) {
				continue
			}
			if pod.Status.Phase == core.PodFailed {
				return "", errors.New("export helper pod failed")
			}
			for _, state := range pod.Status.ContainerStatuses {
				if state.Name == "export" && state.Ready {
					return pod.Name, nil
				}
			}
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
}

func (m *Manager) uploadArchive(ctx context.Context, reader io.Reader, tenant, prefix string) (api.DataUsage, error) {
	var usage api.DataUsage
	archive := tar.NewReader(reader)
	for {
		header, err := archive.Next()
		if errors.Is(err, io.EOF) {
			_, err = io.Copy(io.Discard, reader)
			return usage, err
		}
		if err != nil {
			return usage, err
		}
		name, err := storage.Relative(header.Name)
		if err != nil || name == "" || name != header.Name || header.Typeflag != tar.TypeReg {
			return usage, errors.New("invalid export archive entry")
		}
		if err := m.objectStorage.Upload(ctx, tenant, path.Join(prefix, name), archive, header.Size); err != nil {
			return usage, err
		}
		usage.ObjectCount++
		usage.TotalBytes += header.Size
	}
}
