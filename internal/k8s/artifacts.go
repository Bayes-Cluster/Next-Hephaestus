package k8s

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"log/slog"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/storage"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/store"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/tenant"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	batch "k8s.io/api/batch/v1"
	core "k8s.io/api/core/v1"
	apie "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
)

// RunArtifactTransfers drives the Jobs that publish artifact versions and import job outputs.
func (m *Transfers) RunArtifactTransfers(ctx context.Context, reconciler *tenant.Reconciler) {
	if m.dataStore == nil || m.cfg.StoragePool.SharedStorageClass == "" {
		return
	}
	ticker := time.NewTicker(3 * time.Second)
	defer ticker.Stop()
	for ctx.Err() == nil {
		copies, err := m.dataStore.ArtifactCopies(ctx, "copying")
		if err != nil {
			slog.Error("list artifact copies", "error", err)
		}
		for _, copy := range copies {
			if err := m.reconcileArtifactCopy(ctx, reconciler, copy); err != nil {
				slog.Error("reconcile artifact copy", "version_id", copy.ID, "error", err)
			}
		}
		imports, err := m.dataStore.ArtifactImports(ctx)
		if err != nil {
			slog.Error("list artifact imports", "error", err)
		}
		for _, imp := range imports {
			if err := m.reconcileArtifactImport(ctx, imp); err != nil {
				slog.Error("reconcile artifact import", "version_id", imp.ID, "error", err)
			}
		}
		if m.objectStorage != nil {
			if err := m.cleanArtifactUploads(ctx); err != nil {
				slog.Error("clean artifact uploads", "error", err)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (m *Transfers) cleanArtifactUploads(ctx context.Context) error {
	uploads, err := m.dataStore.ExpiredArtifactUploads(ctx)
	if err != nil {
		return err
	}
	for _, upload := range uploads {
		err := m.releaseArchiveWriter(ctx, upload.Namespace, ArchiveImportJob(upload.ID))
		if err == nil {
			err = m.objectStorage.DeleteArtifactUpload(ctx, upload.TenantID, upload.ID)
		}
		if err == nil {
			err = m.dataStore.CleanArtifactUpload(ctx, upload.ID)
		}
		if err != nil {
			slog.Error("delete artifact upload", "upload_id", upload.ID, "error", err)
		}
	}
	return nil
}

func ArchiveImportJob(uploadID string) string { return ArtifactImportJob(uploadID) }

const archiveImportLifetime = time.Hour
const archiveRecoveryLifetime = 5 * time.Minute
const archiveWriterFinalizer = "next-hephaestus.io/archive-publication"

func (m *Transfers) releaseArchiveWriter(ctx context.Context, namespace, name string) error {
	jobs := m.client.BatchV1().Jobs(namespace)
	job, err := jobs.Get(ctx, name, meta.GetOptions{})
	if apie.IsNotFound(err) {
		return nil
	}
	if err != nil || !slices.Contains(job.Finalizers, archiveWriterFinalizer) {
		return err
	}
	finalizers := slices.DeleteFunc(job.Finalizers, func(value string) bool { return value == archiveWriterFinalizer })
	patch, err := json.Marshal(map[string]any{"metadata": map[string]any{"resourceVersion": job.ResourceVersion, "finalizers": finalizers}})
	if err != nil {
		return err
	}
	_, err = jobs.Patch(ctx, name, types.MergePatchType, patch, meta.PatchOptions{})
	return err
}

// reconcileArtifactImport queues the import Job of a version that is still importing whenever the
// Job is missing, so a save needs no memory of the request, and records the Job's outcome.
func (m *Transfers) reconcileArtifactImport(ctx context.Context, imp store.ArtifactImport) error {
	if imp.RecoveryUntil < 0 {
		return nil
	}
	if imp.RecoveryUntil > 0 && time.Now().Unix() >= imp.RecoveryUntil {
		return m.dataStore.SetArchiveRecoveryDeadline(ctx, imp, -1)
	}
	name := ArtifactImportJob(imp.ID)
	var deadline time.Time
	if spec, ok := strings.CutPrefix(imp.Source, "archive:"); ok {
		var object storage.ArchiveObject
		if err := json.Unmarshal([]byte(spec), &object); err != nil {
			return err
		}
		name = ArchiveImportJob(object.UploadID)
		deadline = imp.CreatedAt.Add(archiveImportLifetime)
		// Start recovery before contacting Kubernetes so lookup and deletion share the probe budget.
		if !time.Now().Before(deadline) {
			if err := m.beginArchiveRecovery(ctx, &imp); err != nil {
				return err
			}
		}
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
	}
	jobs := m.client.BatchV1().Jobs(imp.Namespace)
	job, err := jobs.Get(ctx, name, meta.GetOptions{})
	expired := func() bool { return !deadline.IsZero() && !time.Now().Before(deadline) }
	const timeoutMessage = "Archive import timed out waiting for its Job to finish"
	if apie.IsNotFound(err) {
		if expired() {
			return m.dataStore.FinishArtifactImportSource(ctx, imp.ID, imp.Source, false, timeoutMessage, 0)
		}
		if !deadline.IsZero() {
			var cancel context.CancelFunc
			ctx, cancel = context.WithDeadline(ctx, deadline)
			defer cancel()
		}
		_, err := m.importArtifact(config.WithGroup(ctx, api.Group{ID: imp.Group}), imp.TenantID, imp.Namespace, imp.Source, imp.ArtifactVersion, deadline)
		return err
	}
	if err != nil {
		return err
	}
	if job.Labels[groupLabel] != imp.Group || job.Annotations[importSourceAnnotation] != sourceDigest(imp.Source) {
		// Another import holds the Job name of this version, so the Job's outcome is not this import's.
		return m.dataStore.FinishArtifactImportSource(ctx, imp.ID, imp.Source, false, "another import supplies this version's transfer Job", 0)
	}
	if !deadline.IsZero() && job.DeletionTimestamp != nil {
		if err := m.beginArchiveRecovery(ctx, &imp); err != nil {
			return err
		}
		if slices.Contains(job.Finalizers, meta.FinalizerDeleteDependents) {
			return nil
		}
		return m.reconcileArchivePublication(ctx, imp, job, timeoutMessage)
	}
	for _, c := range job.Status.Conditions {
		if c.Status == core.ConditionTrue && (c.Type == batch.JobComplete || c.Type == batch.JobFailed) {
			var failure string
			if c.Type == batch.JobFailed {
				if !deadline.IsZero() {
					if err := m.beginArchiveRecovery(ctx, &imp); err != nil {
						return err
					}
				}
				if failure, err = m.importFailure(ctx, imp.Namespace, job.Name, c); err != nil {
					failure = c.Reason
				}
				if !deadline.IsZero() {
					return m.reconcileArchivePublication(ctx, imp, job, failure)
				}
			}
			// A successful walk reports the bytes it laid down; the archive path instead copies
			// the uploaded size inside the store.
			size, _ := strconv.ParseInt(strings.TrimSpace(m.jobMessage(ctx, imp.Namespace, job.Name)), 10, 64)
			return m.dataStore.FinishArtifactImportSource(ctx, imp.ID, imp.Source, c.Type == batch.JobComplete, failure, size)
		}
	}
	if expired() && job.DeletionTimestamp == nil {
		if err := m.beginArchiveRecovery(ctx, &imp); err != nil {
			return err
		}
		// Wait for foreground deletion before releasing the version for another attempt.
		err := jobs.Delete(ctx, name, meta.DeleteOptions{
			PropagationPolicy: ptr.To(meta.DeletePropagationForeground),
			Preconditions:     &meta.Preconditions{UID: &job.UID},
		})
		if err != nil && !apie.IsNotFound(err) {
			return err
		}
	}
	return nil
}

func (m *Transfers) beginArchiveRecovery(ctx context.Context, imp *store.ArtifactImport) error {
	if imp.RecoveryUntil != 0 {
		return nil
	}
	until := time.Now().Add(archiveRecoveryLifetime).Unix()
	if err := m.dataStore.SetArchiveRecoveryDeadline(ctx, *imp, until); err != nil {
		return err
	}
	imp.RecoveryUntil = until
	return nil
}

func (m *Transfers) reconcileArchivePublication(ctx context.Context, imp store.ArtifactImport, writer *batch.Job, failure string) error {
	name := writer.Name + "-check"
	jobs := m.client.BatchV1().Jobs(imp.Namespace)
	probe, err := jobs.Get(ctx, name, meta.GetOptions{})
	if apie.IsNotFound(err) {
		target := path.Join("/private", privateArtifactPath(imp.ArtifactVersion))
		job := m.artifactJob(imp.Namespace, name, []string{"check-archive-publication", target, sourceDigest(imp.Source)},
			artifactClaim{"output", tenant.PrivateArtifacts, "/private", "", true})
		job.Spec.ActiveDeadlineSeconds = ptr.To(int64(60))
		_, err := jobs.Create(ctx, job, meta.CreateOptions{})
		if apie.IsAlreadyExists(err) {
			return nil
		}
		return err
	}
	if err != nil {
		return err
	}
	for _, condition := range probe.Status.Conditions {
		if condition.Status != core.ConditionTrue {
			continue
		}
		switch condition.Type {
		case batch.JobFailed:
			return jobs.Delete(ctx, name, meta.DeleteOptions{Preconditions: &meta.Preconditions{UID: &probe.UID}})
		case batch.JobComplete:
			pods, err := m.client.CoreV1().Pods(imp.Namespace).List(ctx, meta.ListOptions{LabelSelector: "batch.kubernetes.io/job-name=" + name})
			if err != nil {
				return err
			}
			for _, pod := range pods.Items {
				if !meta.IsControlledBy(&pod, probe) {
					continue
				}
				for _, container := range pod.Status.ContainerStatuses {
					state := container.State.Terminated
					if container.Name == "transfer" && state != nil && state.ExitCode == 0 {
						switch state.Message {
						case "true":
							return m.dataStore.FinishArtifactImportSource(ctx, imp.ID, imp.Source, true, "", 0)
						case "false":
							return m.dataStore.FinishArtifactImportSource(ctx, imp.ID, imp.Source, false, failure, 0)
						}
					}
				}
			}
			// A completed probe without its Pod result can be repeated safely.
			return jobs.Delete(ctx, name, meta.DeleteOptions{Preconditions: &meta.Preconditions{UID: &probe.UID}})
		}
	}
	return nil
}

// importFailure explains a failed import with the error the transfer helper reported while its Pod
// still carries one, and otherwise with the reason the Job controller recorded.
func (m *Transfers) importFailure(ctx context.Context, ns, job string, condition batch.JobCondition) (string, error) {
	pods, err := m.client.CoreV1().Pods(ns).List(ctx, meta.ListOptions{LabelSelector: "batch.kubernetes.io/job-name=" + job})
	if err != nil {
		return "", err
	}
	for _, pod := range pods.Items {
		for _, status := range pod.Status.ContainerStatuses {
			if state := status.State.Terminated; state != nil && state.ExitCode != 0 && state.Message != "" {
				return state.Message, nil
			}
		}
	}
	if condition.Message != "" {
		return condition.Reason + ": " + condition.Message, nil
	}
	return condition.Reason, nil
}

func (m *Transfers) reconcileArtifactCopy(ctx context.Context, reconciler *tenant.Reconciler, copy store.ArtifactCopy) error {
	ns := tenant.ArtifactNamespace
	name := fmt.Sprintf("artifact-copy-%s-%d", copy.ID, copy.Attempt)
	jobs := m.client.BatchV1().Jobs(ns)
	job, err := jobs.Get(ctx, name, meta.GetOptions{})
	if apie.IsNotFound(err) {
		alias := "artifact-source-" + copy.Namespace
		if len(alias) > 63 {
			alias = bindingVolumeName(alias)
		}
		ready, err := reconciler.EnsureArtifactAlias(ctx, copy.Namespace, tenant.PrivateArtifacts, ns, alias, resource.MustParse("1Mi"))
		if err != nil || !ready {
			return err
		}
		source := privateArtifactPath(copy.ArtifactVersion)
		target := path.Join("/public", artifactPath(copy.Type, copy.Owner, copy.Name, copy.Version))
		previous := ""
		if copy.Predecessor > 0 {
			previous = path.Join("/public", artifactPath(copy.Type, copy.Owner, copy.Name, copy.Predecessor))
		}
		_, err = jobs.Create(ctx, m.artifactJob(ns, name, []string{"artifact-copy", "/private", source, target, previous},
			artifactClaim{"input", alias, "/private", "", true}, artifactClaim{"output", tenant.PublicArtifacts, "/public", "", false}), meta.CreateOptions{})
		if apie.IsAlreadyExists(err) {
			return nil
		}
		return err
	}
	if err != nil {
		return err
	}
	for _, c := range job.Status.Conditions {
		if c.Status == core.ConditionTrue && (c.Type == batch.JobComplete || c.Type == batch.JobFailed) {
			size, _ := strconv.ParseInt(strings.TrimSpace(m.jobMessage(ctx, tenant.ArtifactNamespace, job.Name)), 10, 64)
			return m.dataStore.FinishArtifactCopy(ctx, copy.ID, copy.Attempt, c.Type == batch.JobComplete, size)
		}
	}
	return nil
}

// jobMessage reads the transfer container's termination message of a finished Job: a successful
// import or copy reports the bytes it walked there. An empty message reads as no size.
func (m *Transfers) jobMessage(ctx context.Context, ns, job string) string {
	pods, err := m.client.CoreV1().Pods(ns).List(ctx, meta.ListOptions{LabelSelector: "batch.kubernetes.io/job-name=" + job})
	if err != nil {
		return ""
	}
	for _, pod := range pods.Items {
		for _, container := range pod.Status.ContainerStatuses {
			if state := container.State.Terminated; container.Name == "transfer" && state != nil {
				return state.Message
			}
		}
	}
	return ""
}

type artifactClaim struct {
	name, claim, mount, subPath string
	readOnly                    bool
}

func (m *Transfers) artifactJob(ns, name string, args []string, claims ...artifactClaim) *batch.Job {
	resources := core.ResourceList{
		core.ResourceCPU: resource.MustParse("250m"), core.ResourceMemory: resource.MustParse("256Mi"),
	}
	container := core.Container{Name: "transfer", Image: m.syncImage, Command: []string{syncBinary},
		Args: append([]string{"storage-helper"}, args...), SecurityContext: syncSecurity(),
		// The helper reports an error on stderr; the Pod status then carries it to the control plane.
		TerminationMessagePolicy: core.TerminationMessageFallbackToLogsOnError,
		Resources:                core.ResourceRequirements{Requests: resources, Limits: resources.DeepCopy()}}
	spec := core.PodSpec{AutomountServiceAccountToken: ptr.To(false), RestartPolicy: core.RestartPolicyNever,
		SecurityContext: &core.PodSecurityContext{FSGroup: ptr.To(int64(65532)), FSGroupChangePolicy: ptr.To(core.FSGroupChangeOnRootMismatch)}}
	for _, c := range claims {
		spec.Volumes = append(spec.Volumes, core.Volume{Name: c.name, VolumeSource: core.VolumeSource{
			PersistentVolumeClaim: &core.PersistentVolumeClaimVolumeSource{ClaimName: c.claim, ReadOnly: c.readOnly},
		}})
		container.VolumeMounts = append(container.VolumeMounts, core.VolumeMount{Name: c.name, MountPath: c.mount, SubPath: c.subPath, ReadOnly: c.readOnly})
	}
	spec.Containers = []core.Container{container}
	return &batch.Job{ObjectMeta: meta.ObjectMeta{Name: name, Namespace: ns}, Spec: batch.JobSpec{
		BackoffLimit: ptr.To(int32(0)), ActiveDeadlineSeconds: ptr.To(int64(1800)), TTLSecondsAfterFinished: ptr.To(int32(3600)),
		Template: core.PodTemplateSpec{Spec: spec},
	}}
}

// ArtifactImportJob names the Job that copies an import into a version.
func ArtifactImportJob(versionID string) string { return "artifact-import-" + versionID }

// A transfer Job carries the digest of its import's source, which tells apart the imports that
// may queue a Job of the same name.
const importSourceAnnotation = "next-hephaestus.io/artifact-import-source-sha256"

func sourceDigest(source string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(source))) }

// WorkspaceSource returns the import source for a run directory a job retained on the workspace
// claim. The claim must exist: without it the import Job could never start.
func (m *Transfers) WorkspaceSource(ctx context.Context, ns, dir string) (string, error) {
	if !relativeDirectory(dir) {
		return "", api.Error{Code: "NOT_FOUND", Message: "run has no retained working directory"}
	}
	claim, err := m.client.CoreV1().PersistentVolumeClaims(ns).Get(ctx, m.cfg.Tenant.Workspace.Name, meta.GetOptions{})
	if apie.IsNotFound(err) || err == nil && claim.DeletionTimestamp != nil {
		return "", api.Error{Code: "NOT_FOUND", Message: "workspace volume not found"}
	}
	return "workspace:" + dir, err
}

func relativeDirectory(dir string) bool {
	return dir != "." && path.Clean(dir) == dir && !strings.HasPrefix(dir, "/") && dir != ".." && !strings.HasPrefix(dir, "../")
}

func (m *Transfers) ImportArtifact(ctx context.Context, tenantID, ns, source string, version api.ArtifactVersion) (string, error) {
	return m.importArtifact(ctx, tenantID, ns, source, version, time.Time{})
}

func (m *Transfers) importArtifact(ctx context.Context, tenantID, ns, source string, version api.ArtifactVersion, deadline time.Time) (string, error) {
	name := ArtifactImportJob(version.ID)
	var job *batch.Job
	target := privateArtifactPath(version)
	output := artifactClaim{"output", tenant.PrivateArtifacts, "/private", target, false}
	switch {
	case !deadline.IsZero() && strings.HasPrefix(source, "archive:"):
		if m.objectStorage == nil {
			return "", invalid("platform object storage is disabled")
		}
		var object storage.ArchiveObject
		if err := json.Unmarshal([]byte(strings.TrimPrefix(source, "archive:")), &object); err != nil {
			return "", err
		}
		name = ArchiveImportJob(object.UploadID)
		read, err := m.objectStorage.PresignArchiveRead(ctx, tenantID, object, deadline)
		if err != nil {
			return "", err
		}
		spec, err := json.Marshal(storage.ArchiveRead{URL: read.URL, ETag: object.ETag, Size: object.Size, Deadline: deadline, Publication: sourceDigest(source)})
		if err != nil {
			return "", err
		}
		output.subPath = ""
		job = m.artifactJob(ns, name, []string{"unpack-archive-object", string(spec), path.Join("/private", target)}, output)
		job.Finalizers = []string{archiveWriterFinalizer}
	case strings.HasPrefix(source, "ext-s3://"):
		spec, env, err := m.externalTransfer(ctx, tenantID, ns, strings.TrimPrefix(source, "ext-s3://"))
		if err != nil {
			return "", err
		}
		job = m.artifactJob(ns, name, []string{"prefetch-external", spec, "/private", "report-size"}, output)
		job.Spec.Template.Spec.Containers[0].Env = env
	case strings.HasPrefix(source, "workspace:"):
		dir := strings.TrimPrefix(source, "workspace:")
		if !relativeDirectory(dir) {
			return "", invalid("workspace source must be a relative directory")
		}
		output.subPath = ""
		job = m.artifactJob(ns, name, []string{"artifact-import-workspace", "/workspace", dir, path.Join("/private", target)}, output,
			artifactClaim{"input", m.cfg.Tenant.Workspace.Name, "/workspace", "", true})
	default:
		return "", invalid("source must be workspace:relative/path or ext-s3://source/prefix")
	}
	job.Annotations = map[string]string{importSourceAnnotation: sourceDigest(source)}
	job.Labels = map[string]string{queueLabel: config.QueueName(config.Group(ctx).ID), groupLabel: config.Group(ctx).ID}
	// Imports use unit rates for their fixed resource requests.
	job.Spec.Template.Labels = map[string]string{
		managedLabel: managedValue, kindLabel: api.KindJob, meterNameLabel: name, groupLabel: job.Labels[groupLabel],
	}
	job.Spec.Suspend = ptr.To(true)
	jobs := m.client.BatchV1().Jobs(ns)
	_, err := jobs.Create(ctx, job, meta.CreateOptions{})
	if apie.IsAlreadyExists(err) {
		existing, err := jobs.Get(ctx, name, meta.GetOptions{})
		if err != nil {
			return "", err
		}
		if existing.Labels[groupLabel] != job.Labels[groupLabel] {
			return "", api.Error{Code: "CONFLICT", Message: "this version already has an import under another group"}
		}
		if existing.Annotations[importSourceAnnotation] == job.Annotations[importSourceAnnotation] {
			return name, nil
		}
		return "", api.Error{Code: "CONFLICT", Message: "this version already has an import from another source"}
	}
	if err != nil {
		return "", fmt.Errorf("create artifact import job: %w", err)
	}
	return name, nil
}

// StaticArtifacts lists the datasets configured for a group as public artifacts of the registry.
func (m *Transfers) StaticArtifacts(ctx context.Context) []api.Artifact {
	out := []api.Artifact{}
	for _, d := range m.cfg.GroupDatasets(config.Group(ctx)) {
		id := "static-" + d.Name
		v := api.ArtifactVersion{ID: id + "-v1", ArtifactID: id, Owner: "public", Name: d.Name, Type: "dataset", Version: 1, Status: "approved"}
		out = append(out, api.Artifact{ID: id, Owner: v.Owner, Name: d.Name, Type: v.Type, Description: d.Description, Tags: []string{},
			Versions: []api.ArtifactVersion{v}})
	}
	return out
}

func (m *Transfers) ArtifactOwner(namespace string) string {
	return strings.TrimPrefix(namespace, m.cfg.Tenant.NamespacePrefix)
}

func ValidArtifactType(kind string) bool { return kind == "dataset" || kind == "model" }

func ValidArtifactName(name string) bool { return config.IsLabel(name) }

const (
	MaxArtifactDescription = 1024
	MaxArtifactTags        = 20
)

// ArtifactDescription returns the description of an artifact without surrounding whitespace. It
// is plain text of at most MaxArtifactDescription characters; paragraphs and tabs are kept.
func ArtifactDescription(description string) (string, error) {
	description = strings.ReplaceAll(strings.TrimSpace(description), "\r\n", "\n")
	if utf8.RuneCountInString(description) > MaxArtifactDescription ||
		strings.IndexFunc(description, func(r rune) bool { return unicode.IsControl(r) && r != '\n' && r != '\t' }) >= 0 {
		return "", invalid("description must be plain text of at most %d characters", MaxArtifactDescription)
	}
	return description, nil
}

// ArtifactTags returns the tags of an artifact trimmed, lowercased and sorted without repeats.
// Each one is an RFC 1123 label, as a topic is on a code host, so that a tag is matched whole
// and can be typed into a command line.
func ArtifactTags(tags []string) ([]string, error) {
	out := make([]string, 0, len(tags))
	for _, tag := range tags {
		out = append(out, strings.ToLower(strings.TrimSpace(tag)))
	}
	slices.Sort(out)
	out = slices.Compact(out)
	for _, tag := range out {
		if !config.IsLabel(tag) {
			return nil, invalid("tags must be RFC 1123 labels such as llm or computer-vision")
		}
	}
	if len(out) > MaxArtifactTags {
		return nil, invalid("an artifact carries at most %d tags", MaxArtifactTags)
	}
	return out, nil
}
