package k8s

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/billing"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/store"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/tenant"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	batch "k8s.io/api/batch/v1"
	core "k8s.io/api/core/v1"
	apie "k8s.io/apimachinery/pkg/api/errors"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/utils/ptr"
)

func TestGroupArtifactBinding(t *testing.T) {
	ctx := t.Context()
	dsn := filepath.Join(t.TempDir(), "artifacts.db")
	db := reopenStore(t, dsn)
	raw, err := sql.Open("sqlite", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	admin := api.UserInfo{Role: "admin"}
	// A group from before generated IDs keeps the ID its administrator typed.
	if _, err := raw.ExecContext(ctx, "INSERT INTO groups (id,display_name) VALUES ('-lab','-lab')"); err != nil {
		t.Fatal(err)
	}
	var users []api.AdminTenantInfo
	for _, name := range []string{"alice", "bob"} {
		u, err := db.UpsertIdentity(ctx, api.UserInfo{Issuer: "test", Subject: name, Username: name}, true, false, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := db.SetGroupMember(ctx, admin, "-lab", u.ID, "member"); err != nil {
			t.Fatal(err)
		}
		users = append(users, u)
	}
	alice, bob := users[0], users[1]
	a, _, err := db.CreateArtifact(ctx, alice.ID, "group/-lab", "model", "weights", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.RequestPublication(ctx, bob.ID, a.ID, 1, true, true); err == nil {
		t.Fatal("admin member could publish another member's group artifact")
	}
	v, err := db.RequestPublication(ctx, alice.ID, a.ID, 1, true, true)
	if err != nil || v.Status != "copying" {
		t.Fatalf("publish = %+v, %v", v, err)
	}
	if err := db.FinishArtifactCopy(ctx, v.ID, 1, true, 0); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load("../../configs/server.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	cfg.StoragePool.SharedStorageClass = "shared"
	storage := Storage{dependencies: &dependencies{cfg: cfg, dataStore: db}}
	groupCtx := config.WithGroup(ctx, api.Group{ID: "-lab"})
	b, err := api.ParseBinding("artifact:group/-lab/weights@v1:/model")
	if err != nil {
		t.Fatal(err)
	}
	pod := core.PodSpec{Containers: []core.Container{{Name: "main"}}}
	if err := storage.addBindings(groupCtx, bob.Namespace, []api.DataBinding{b}, map[string]bool{}, false, &pod); err != nil {
		t.Fatal(err)
	}
	mount, claim := pod.Containers[0].VolumeMounts[0], pod.Volumes[0].PersistentVolumeClaim
	if !mount.ReadOnly || mount.SubPath != "group/-lab/models/weights/v1" || !claim.ReadOnly || claim.ClaimName != tenant.PublicArtifactsRO {
		t.Fatalf("mount = %+v, claim = %+v", mount, claim)
	}
	if _, err := storage.resolveBinding(config.WithGroup(ctx, api.Group{ID: "other"}), bob.Namespace, b); err == nil {
		t.Fatal("cross-group binding succeeded")
	}
	for _, bad := range []api.DataBinding{
		{Type: "artifact", Source: "group/../weights@v1", MountPath: "/model"},
		{Type: "artifact", Source: b.Source, MountPath: "/model/../other"},
		{Type: "artifact", Source: b.Source, MountPath: "/model", Mode: "rw"},
	} {
		if err := storage.addBindings(groupCtx, bob.Namespace, []api.DataBinding{bad}, map[string]bool{}, false, &pod); err == nil {
			t.Fatalf("accepted binding %+v", bad)
		}
	}
	if err := db.RemoveGroupMember(ctx, admin, "-lab", bob.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := storage.resolveBinding(groupCtx, bob.Namespace, b); err == nil {
		t.Fatal("former member could bind")
	}
	if _, err := db.ArtifactBinding(ctx, bob.Namespace, "group/-lab", "weights", 1, false); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("former member lookup = %v", err)
	}
}

func TestArtifactMetadata(t *testing.T) {
	tags, err := ArtifactTags([]string{" NLP ", "llm", "nlp"})
	if err != nil || !slices.Equal(tags, []string{"llm", "nlp"}) {
		t.Fatalf("tags = %q, %v", tags, err)
	}
	if tags, err := ArtifactTags(nil); err != nil || tags == nil || len(tags) != 0 {
		t.Fatalf("no tags = %q, %v", tags, err)
	}
	var limit []string
	for i := range MaxArtifactTags {
		limit = append(limit, fmt.Sprintf("tag-%d", i))
	}
	if _, err := ArtifactTags(limit); err != nil {
		t.Fatalf("%d tags = %v", len(limit), err)
	}
	for _, bad := range [][]string{{"computer vision"}, {"-lead"}, {"a_b"}, {""}, {"llm", ""}, append(slices.Clone(limit), "one-more")} {
		if _, err := ArtifactTags(bad); err == nil {
			t.Errorf("accepted tags %q", bad)
		}
	}
	for description, want := range map[string]string{"": "", "  Payments\t2019–2024\r\nready ": "Payments\t2019–2024\nready"} {
		got, err := ArtifactDescription(description)
		if err != nil || got != want {
			t.Errorf("description %q = %q, %v, want %q", description, got, err, want)
		}
	}
	for _, bad := range []string{strings.Repeat("字", MaxArtifactDescription+1), "line\x00", "line\x1b[31m"} {
		if _, err := ArtifactDescription(bad); err == nil {
			t.Errorf("accepted description %q", bad)
		}
	}
}

func TestArtifactImportMetersSelectedGroup(t *testing.T) {
	ctx := t.Context()
	cfg, err := config.Load("../../configs/server.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Billing.Mode = "prepaid"
	cfg.Billing.RateCard.CPUCoreHourMicros = 240000
	cfg.Billing.RateCard.MemoryGiBHourMicros = 240000
	db, err := store.Open(ctx, "sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	alice, err := db.UpsertIdentity(ctx, api.UserInfo{Issuer: "test", Subject: "alice", Username: "alice"}, true, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, group := range []string{"lab", "research"} {
		if _, err := db.CreateGroup(ctx, api.CreateGroupRequest{DisplayName: group}, "admin"); err != nil {
			t.Fatal(err)
		}
		if err := db.SetGroupMember(ctx, api.UserInfo{Role: "admin"}, group, alice.ID, "member"); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.SetDefaultGroup(ctx, alice.ID, "lab"); err != nil {
		t.Fatal(err)
	}
	client := fake.NewSimpleClientset()
	services := New(client, nil, cfg)
	ns := alice.Namespace
	importCtx := config.WithGroup(ctx, api.Group{ID: "research"})
	name, err := services.Transfers.ImportArtifact(importCtx, alice.ID, ns, "workspace:incoming",
		api.ArtifactVersion{ID: "fixture", Type: "dataset", Name: "training", Version: 1})
	if err != nil {
		t.Fatal(err)
	}
	job, err := client.BatchV1().Jobs(ns).Get(ctx, name, meta.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	internal := services.Transfers.artifactJob(ns, "publish-copy", []string{"artifact-copy"})
	for _, j := range []*core.PodTemplateSpec{&job.Spec.Template, &internal.Spec.Template} {
		pod := &core.Pod{ObjectMeta: *j.ObjectMeta.DeepCopy(), Spec: *j.Spec.DeepCopy(), Status: core.PodStatus{Phase: core.PodRunning}}
		pod.Name, pod.Namespace = name, ns
		if j == &internal.Spec.Template {
			pod.Name = internal.Name
		}
		pod.UID = types.UID(pod.Name)
		if _, err := client.CoreV1().Pods(ns).Create(ctx, pod, meta.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now().UTC().Truncate(time.Minute)
	engine := billing.Engine{Store: db, Source: services.Observer, Config: cfg}
	if err := engine.Tick(ctx, now); err != nil {
		t.Fatal(err)
	}
	research, err := db.Usage(ctx, "research", "", now, now.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if len(research) != 1 || research[0].TenantID != alice.ID || research[0].WorkloadName != name ||
		research[0].CPUMillis != 250 || research[0].MemoryMiB != 256 || research[0].CostMicros != 2000 {
		t.Fatalf("research usage = %+v", research)
	}
	lab, err := db.Usage(ctx, "lab", "", now, now.Add(time.Minute))
	if err != nil || len(lab) != 0 {
		t.Fatalf("lab usage = %+v, %v", lab, err)
	}
}

func TestImportReusesInternalJobForSameSource(t *testing.T) {
	ctx := t.Context()
	cfg, err := config.Load("../../configs/server.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	const ns = "u-alice"
	client := fake.NewSimpleClientset()
	transfers := New(client, nil, cfg).Transfers
	version := api.ArtifactVersion{ID: "fixture", Type: "dataset", Name: "training", Version: 1}
	const name = "artifact-import-fixture"
	for range 2 {
		got, err := transfers.ImportArtifact(groupContext(ctx), "alice", ns, "workspace:incoming", version)
		if err != nil || got != name {
			t.Fatalf("ImportArtifact = %q, %v, want %q", got, err, name)
		}
	}
	_, err = transfers.ImportArtifact(groupContext(ctx), "alice", ns, "workspace:different", version)
	var detail api.Error
	if !errors.As(err, &detail) || detail.Code != "CONFLICT" {
		t.Fatalf("ImportArtifact from a different source = %v, want CONFLICT", err)
	}
	job, err := client.BatchV1().Jobs(ns).Get(ctx, name, meta.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !ptr.Deref(job.Spec.Suspend, false) || job.Labels[queueLabel] != config.QueueName("lab") || job.Labels[groupLabel] != "lab" {
		t.Fatalf("import helper is not queued for admission: suspend = %v, labels = %v", job.Spec.Suspend, job.Labels)
	}
}

func TestWorkspaceSource(t *testing.T) {
	ctx := t.Context()
	cfg, err := config.Load("../../configs/server.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	claim := func(ns string, deleting bool) *core.PersistentVolumeClaim {
		c := &core.PersistentVolumeClaim{ObjectMeta: meta.ObjectMeta{Name: cfg.Tenant.Workspace.Name, Namespace: ns},
			Status: core.PersistentVolumeClaimStatus{Phase: core.ClaimBound}}
		if deleting {
			now := meta.NewTime(time.Now())
			c.DeletionTimestamp = &now
		}
		return c
	}
	transfers := New(fake.NewSimpleClientset(claim("u-alice", false), claim("u-bob", true)), nil, cfg).Transfers
	if source, err := transfers.WorkspaceSource(ctx, "u-alice", "runs/train/abc"); err != nil || source != "workspace:runs/train/abc" {
		t.Fatalf("WorkspaceSource = %q, %v", source, err)
	}
	// u-carol has no claim and u-bob's is being deleted.
	for _, ns := range []string{"u-carol", "u-bob"} {
		var detail api.Error
		if _, err := transfers.WorkspaceSource(ctx, ns, "runs/train/abc"); !errors.As(err, &detail) || detail.Code != "NOT_FOUND" || detail.Message != "workspace volume not found" {
			t.Errorf("WorkspaceSource in %s = %v, want NOT_FOUND", ns, err)
		}
	}
	var detail api.Error
	if _, err := transfers.WorkspaceSource(ctx, "u-alice", "../other"); !errors.As(err, &detail) || detail.Code != "NOT_FOUND" || detail.Message != "run has no retained working directory" {
		t.Fatalf("WorkspaceSource outside the workspace = %v", err)
	}
}

func TestArtifactImportReconcile(t *testing.T) {
	ctx := t.Context()
	cfg, err := config.Load("../../configs/server.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	cfg.StoragePool.SharedStorageClass = "shared"
	db, err := store.Open(ctx, "sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	alice, err := db.UpsertIdentity(ctx, api.UserInfo{Issuer: "test", Subject: "alice", Username: "alice"}, true, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.CreateGroup(ctx, api.CreateGroupRequest{DisplayName: "lab"}, "admin"); err != nil {
		t.Fatal(err)
	}
	if err := db.SetGroupMember(ctx, api.UserInfo{Role: "admin"}, "lab", alice.ID, "member"); err != nil {
		t.Fatal(err)
	}
	client := fake.NewSimpleClientset()
	services := New(client, nil, cfg)
	if err := services.Transfers.ConfigureData(db); err != nil {
		t.Fatal(err)
	}
	jobs := client.BatchV1().Jobs(alice.Namespace)
	for _, outcome := range []string{"missing", "false", "true", "foreground"} {
		name := "timeout-" + outcome
		_, v, err := db.CreateArtifact(ctx, alice.ID, "alice", "model", name, "", nil)
		if err != nil {
			t.Fatal(err)
		}
		u := store.ArtifactUpload{ID: name, TenantID: alice.ID, Group: "lab", VersionID: v.ID, Size: 42, Expires: time.Now().Add(time.Minute).Unix()}
		if err := db.StartArtifactUpload(ctx, v.ArtifactID, u); err != nil {
			t.Fatal(err)
		}
		source := `archive:{"UploadID":"` + name + `"}`
		if err := db.ConfirmArtifactUpload(ctx, v.ArtifactID, u, source); err != nil {
			t.Fatal(err)
		}
		imports, err := db.ArtifactImports(ctx)
		if err != nil || len(imports) != 1 {
			t.Fatalf("imports: %v, %v", imports, err)
		}
		imp := imports[0]
		if outcome == "missing" {
			if err := services.Transfers.reconcileArtifactImport(ctx, imp); err == nil {
				t.Fatal("expected create failure with object storage disabled")
			}
		} else {
			stopped := meta.Now()
			_, err := jobs.Create(ctx, &batch.Job{ObjectMeta: meta.ObjectMeta{
				Name: ArchiveImportJob(name), Labels: map[string]string{groupLabel: "lab"},
				Annotations:       map[string]string{importSourceAnnotation: sourceDigest(source)},
				DeletionTimestamp: &stopped, Finalizers: []string{archiveWriterFinalizer},
			}}, meta.CreateOptions{})
			if err != nil {
				t.Fatal(err)
			}
		}
		imp.CreatedAt = time.Now().Add(-2 * archiveImportLifetime)
		if outcome == "foreground" {
			writer, err := jobs.Get(ctx, ArchiveImportJob(name), meta.GetOptions{})
			if err != nil {
				t.Fatal(err)
			}
			writer.Finalizers = append(writer.Finalizers, meta.FinalizerDeleteDependents)
			if _, err := jobs.Update(ctx, writer, meta.UpdateOptions{}); err != nil {
				t.Fatal(err)
			}
			reconcile := func() {
				t.Helper()
				if err := services.Transfers.reconcileArtifactImport(ctx, imp); err != nil {
					t.Fatal(err)
				}
				if _, err := jobs.Get(ctx, writer.Name+"-check", meta.GetOptions{}); !apie.IsNotFound(err) {
					t.Fatalf("probe started while writer was stopping: %v", err)
				}
			}
			reconcile()
			active, err := db.ArtifactImports(ctx)
			if err != nil || len(active) != 1 || active[0].RecoveryUntil <= time.Now().Unix() {
				t.Fatalf("foreground deletion has no recovery budget: %v, %v", active, err)
			}
			imp.RecoveryUntil = active[0].RecoveryUntil
			expired := time.Now().Add(-time.Minute).Unix()
			if err := db.SetArchiveRecoveryDeadline(ctx, imp, expired); err != nil {
				t.Fatal(err)
			}
			imp.RecoveryUntil = expired
			reconcile()
			paused, err := db.PrivateArtifactVersion(ctx, alice.ID, v.ArtifactID, v.Version)
			if err != nil || paused.Import == nil || paused.Import.Status != "recovery_paused" {
				t.Fatalf("foreground recovery did not pause: %+v, %v", paused, err)
			}
			replacement := u
			replacement.ID += "-replacement"
			if err := db.StartArtifactUpload(ctx, v.ArtifactID, replacement); err == nil {
				t.Fatal("replacement upload was admitted while the old writer was stopping")
			}
			if err := db.ResumeArchiveRecovery(ctx, alice.ID, "other-group", v.ID); err == nil {
				t.Fatal("another group resumed recovery")
			}
			if err := db.ResumeArchiveRecovery(ctx, alice.ID, "lab", v.ID); err != nil {
				t.Fatal(err)
			}
			imp.RecoveryUntil = 0
			reconcile()
			writer.Finalizers = []string{archiveWriterFinalizer}
			if _, err := jobs.Update(ctx, writer, meta.UpdateOptions{}); err != nil {
				t.Fatal(err)
			}
			outcome = "true"
		}
		if outcome != "missing" {
			if err := services.Transfers.reconcileArtifactImport(ctx, imp); err != nil {
				t.Fatal(err)
			}
			probe, err := jobs.Get(ctx, ArchiveImportJob(name)+"-check", meta.GetOptions{})
			if err != nil {
				t.Fatal(err)
			}
			probe.UID = types.UID(name)
			if name == "timeout-true" {
				probe.Status.Conditions = []batch.JobCondition{{Type: batch.JobFailed, Status: core.ConditionTrue}}
				if _, err := jobs.Update(ctx, probe, meta.UpdateOptions{}); err != nil {
					t.Fatal(err)
				}
				active, err := db.ArtifactImports(ctx)
				if err != nil || len(active) != 1 || active[0].RecoveryUntil <= time.Now().Unix() {
					t.Fatalf("missing durable recovery budget: %v, %v", active, err)
				}
				imp.RecoveryUntil = active[0].RecoveryUntil
				for range 2 {
					if err := services.Transfers.reconcileArtifactImport(ctx, imp); err != nil {
						t.Fatal(err)
					}
					if err := services.Transfers.reconcileArtifactImport(ctx, imp); err != nil {
						t.Fatal(err)
					}
					if _, err := jobs.Update(ctx, probe, meta.UpdateOptions{}); err != nil {
						t.Fatal(err)
					}
				}
				expired := time.Now().Add(-time.Minute).Unix()
				if err := db.SetArchiveRecoveryDeadline(ctx, imp, expired); err != nil {
					t.Fatal(err)
				}
				imp.RecoveryUntil = expired
				if err := services.Transfers.reconcileArtifactImport(ctx, imp); err != nil {
					t.Fatal(err)
				}
				paused, err := db.PrivateArtifactVersion(ctx, alice.ID, v.ArtifactID, v.Version)
				if err != nil || paused.Import == nil || paused.Import.Status != "recovery_paused" {
					t.Fatalf("recovery did not pause: %+v, %v", paused, err)
				}
				if pending, err := db.ArtifactImports(ctx); err != nil || len(pending) != 0 {
					t.Fatalf("paused import remains queued: %v, %v", pending, err)
				}
				if err := db.ResumeArchiveRecovery(ctx, alice.ID, "other-group", v.ID); err == nil {
					t.Fatal("another group resumed recovery")
				}
				if err := db.ResumeArchiveRecovery(ctx, alice.ID, "lab", v.ID); err != nil {
					t.Fatal(err)
				}
				imp.RecoveryUntil = 0
			}
			probe.Status.Conditions = []batch.JobCondition{{Type: batch.JobComplete, Status: core.ConditionTrue}}
			if _, err := jobs.Update(ctx, probe, meta.UpdateOptions{}); err != nil {
				t.Fatal(err)
			}
			_, err = client.CoreV1().Pods(alice.Namespace).Create(ctx, &core.Pod{
				ObjectMeta: meta.ObjectMeta{Name: probe.Name, OwnerReferences: []meta.OwnerReference{*meta.NewControllerRef(probe, batch.SchemeGroupVersion.WithKind("Job"))},
					Labels: map[string]string{"batch.kubernetes.io/job-name": probe.Name}},
				Status: core.PodStatus{ContainerStatuses: []core.ContainerStatus{{Name: "transfer",
					State: core.ContainerState{Terminated: &core.ContainerStateTerminated{Message: outcome}}}}},
			}, meta.CreateOptions{})
			if err != nil {
				t.Fatal(err)
			}
		}
		for range 2 {
			if err := services.Transfers.reconcileArtifactImport(ctx, imp); err != nil {
				t.Fatal(err)
			}
		}
		got, err := db.PrivateArtifactVersion(ctx, alice.ID, v.ArtifactID, v.Version)
		want := "failed"
		if outcome == "true" {
			want = "imported"
		}
		if err != nil || got.Import == nil || got.Import.Status != want {
			t.Fatalf("timed out version: %+v, %v", got, err)
		}
		if want == "failed" {
			u.ID += "-retry"
			if err := db.StartArtifactUpload(ctx, v.ArtifactID, u); err != nil {
				t.Fatalf("retry: %v", err)
			}
			if err := db.FinishArtifactImport(ctx, v.ID, false, "test cleanup", 0); err != nil {
				t.Fatal(err)
			}
		}
	}
	save := func(key, owner, name string) (api.ArtifactVersion, store.ArtifactImport) {
		t.Helper()
		v, err := db.SaveJobArtifact(ctx, store.JobArtifactSave{TenantID: alice.ID, Key: key, JobUID: "job-" + key, Group: "lab",
			Owner: owner, Type: "model", Name: name, Source: "workspace:runs/train/" + key})
		if err != nil {
			t.Fatal(err)
		}
		imports, err := db.ArtifactImports(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if i := slices.IndexFunc(imports, func(imp store.ArtifactImport) bool { return imp.ID == v.ID }); i >= 0 {
			return v, imports[i]
		}
		t.Fatalf("save %q is not queued for transfer", key)
		return v, store.ArtifactImport{}
	}
	importOf := func(id string) *api.ArtifactImportState {
		items, _, err := db.Artifacts(ctx, alice.ID, "lab", api.ArtifactListOptions{Type: "model", Limit: 50})
		if err != nil {
			t.Fatal(err)
		}
		for _, a := range items {
			for _, v := range a.Versions {
				if v.ID == id {
					return v.Import
				}
			}
		}
		return nil
	}
	awaitJob := func(name string) *batch.Job {
		t.Helper()
		for deadline := time.Now().Add(5 * time.Second); ; {
			job, err := jobs.Get(ctx, name, meta.GetOptions{})
			if err == nil {
				return job
			}
			if !apie.IsNotFound(err) || time.Now().After(deadline) {
				t.Fatalf("import Job %s: %v", name, err)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	end := func(name string, condition batch.JobCondition) {
		t.Helper()
		job, err := jobs.Get(ctx, name, meta.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		job.Status.Conditions = []batch.JobCondition{condition}
		if _, err := jobs.Update(ctx, job, meta.UpdateOptions{}); err != nil {
			t.Fatal(err)
		}
	}

	// The transfer loop queues the Job of a save; nothing runs before it.
	first, pending := save("one", "alice", "weights")
	name := ArtifactImportJob(first.ID)
	if _, err := jobs.Get(ctx, name, meta.GetOptions{}); !apie.IsNotFound(err) {
		t.Fatalf("import queued before the transfer loop ran: %v", err)
	}
	run, cancel := context.WithCancel(ctx)
	defer cancel()
	go services.Transfers.RunArtifactTransfers(run, nil)
	job := awaitJob(name)
	pod := job.Spec.Template.Spec
	transfer := pod.Containers[0]
	if !slices.Equal(transfer.Args, []string{"storage-helper", "artifact-import-workspace", "/workspace", "runs/train/one", "/private/models/weights/v1"}) ||
		len(pod.Volumes) != 2 || pod.Volumes[0].Name != "output" || pod.Volumes[0].PersistentVolumeClaim.ClaimName != tenant.PrivateArtifacts ||
		pod.Volumes[0].PersistentVolumeClaim.ReadOnly || pod.Volumes[1].Name != "input" ||
		pod.Volumes[1].PersistentVolumeClaim.ClaimName != cfg.Tenant.Workspace.Name || !pod.Volumes[1].PersistentVolumeClaim.ReadOnly ||
		!slices.EqualFunc(transfer.VolumeMounts, []core.VolumeMount{
			{Name: "output", MountPath: "/private"}, {Name: "input", MountPath: "/workspace", ReadOnly: true},
		}, func(a, b core.VolumeMount) bool {
			return a.Name == b.Name && a.MountPath == b.MountPath && a.SubPath == b.SubPath && a.ReadOnly == b.ReadOnly
		}) {
		t.Fatalf("import Job = %+v", job.Spec.Template.Spec)
	}
	if job.Labels[queueLabel] != config.QueueName("lab") || job.Labels[groupLabel] != "lab" || !ptr.Deref(job.Spec.Suspend, false) ||
		transfer.TerminationMessagePolicy != core.TerminationMessageFallbackToLogsOnError {
		t.Fatalf("import Job labels = %v, suspend = %v, termination message policy = %q", job.Labels, job.Spec.Suspend, transfer.TerminationMessagePolicy)
	}

	// A leader with no memory of the queueing observes the Job and records its end.
	leader := New(client, nil, cfg)
	if err := leader.Transfers.ConfigureData(db); err != nil {
		t.Fatal(err)
	}
	end(name, batch.JobCondition{Type: batch.JobComplete, Status: core.ConditionTrue})
	if err := leader.Transfers.reconcileArtifactImport(ctx, pending); err != nil {
		t.Fatal(err)
	}
	if state := importOf(first.ID); !reflect.DeepEqual(state, &api.ArtifactImportState{Status: "imported", JobUID: "job-one"}) {
		t.Fatalf("import after a complete Job = %+v", state)
	}
	// A finished import is no longer driven, even once its Job is gone.
	if err := jobs.Delete(ctx, name, meta.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	if imports, err := db.ArtifactImports(ctx); err != nil || len(imports) != 0 {
		t.Fatalf("finished import stays queued: %+v, %v", imports, err)
	}

	// A failed import records the error the transfer helper reported.
	second, pending := save("two", "alice", "weights")
	if err := leader.Transfers.reconcileArtifactImport(ctx, pending); err != nil {
		t.Fatal(err)
	}
	const helperError = `storage helper failed error="artifact entry \"snapshots/rev/model.safetensors\" is not a regular file or directory"`
	helper := &core.Pod{ObjectMeta: meta.ObjectMeta{Name: "import-helper", Namespace: alice.Namespace,
		Labels: map[string]string{"batch.kubernetes.io/job-name": ArtifactImportJob(second.ID)}},
		Status: core.PodStatus{ContainerStatuses: []core.ContainerStatus{{
			Name: "transfer", State: core.ContainerState{Terminated: &core.ContainerStateTerminated{ExitCode: 1, Message: helperError}},
		}}}}
	if _, err := client.CoreV1().Pods(alice.Namespace).Create(ctx, helper, meta.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	backoffLimit := batch.JobCondition{Type: batch.JobFailed, Status: core.ConditionTrue, Reason: "BackoffLimitExceeded",
		Message: "Job has reached the specified backoff limit"}
	end(ArtifactImportJob(second.ID), backoffLimit)
	if err := leader.Transfers.reconcileArtifactImport(ctx, pending); err != nil {
		t.Fatal(err)
	}
	if state := importOf(second.ID); !reflect.DeepEqual(state, &api.ArtifactImportState{Status: "failed", Error: helperError, JobUID: "job-two"}) {
		t.Fatalf("import after a failed Job = %+v", state)
	}
	// A Job that fails without a helper message, such as a deadline, records the Job's reason.
	deadline, pending := save("deadline", "alice", "weights")
	if err := leader.Transfers.reconcileArtifactImport(ctx, pending); err != nil {
		t.Fatal(err)
	}
	end(ArtifactImportJob(deadline.ID), batch.JobCondition{Type: batch.JobFailed, Status: core.ConditionTrue,
		Reason: "DeadlineExceeded", Message: "Job was active longer than specified deadline"})
	if err := leader.Transfers.reconcileArtifactImport(ctx, pending); err != nil {
		t.Fatal(err)
	}
	if state := importOf(deadline.ID); !reflect.DeepEqual(state, &api.ArtifactImportState{
		Status: "failed", Error: "DeadlineExceeded: Job was active longer than specified deadline", JobUID: "job-deadline",
	}) {
		t.Fatalf("import after a deadline = %+v", state)
	}

	// An import whose Job disappears before it ends is queued again.
	third, pending := save("three", "alice", "weights")
	name = ArtifactImportJob(third.ID)
	if err := leader.Transfers.reconcileArtifactImport(ctx, pending); err != nil {
		t.Fatal(err)
	}
	if err := jobs.Delete(ctx, name, meta.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := leader.Transfers.reconcileArtifactImport(ctx, pending); err != nil {
		t.Fatal(err)
	}
	awaitJob(name)
	if state := importOf(third.ID); state.Status != "importing" {
		t.Fatalf("import after its Job vanished = %+v", state)
	}

	// A group artifact imports under its group prefix, where the publication Job reads it.
	shared, pending := save("group", "group/lab", "shared")
	if err := leader.Transfers.reconcileArtifactImport(ctx, pending); err != nil {
		t.Fatal(err)
	}
	job = awaitJob(ArtifactImportJob(shared.ID))
	if args := job.Spec.Template.Spec.Containers[0].Args; args[3] != "runs/train/group" || args[4] != "/private/group/lab/models/shared/v1" {
		t.Fatalf("group import args = %v", args)
	}

	// A Job that another import queued under the name of a saved version never counts as the save's.
	taken, pending := save("taken", "alice", "weights")
	if _, err := leader.Transfers.ImportArtifact(ctx, alice.ID, alice.Namespace, "workspace:elsewhere", taken); err != nil {
		t.Fatal(err)
	}
	if err := leader.Transfers.reconcileArtifactImport(ctx, pending); err != nil {
		t.Fatal(err)
	}
	if state := importOf(taken.ID); !reflect.DeepEqual(state, &api.ArtifactImportState{
		Status: "failed", Error: "another import supplies this version's transfer Job", JobUID: "job-taken",
	}) {
		t.Fatalf("import whose Job another import supplied = %+v", state)
	}
}
