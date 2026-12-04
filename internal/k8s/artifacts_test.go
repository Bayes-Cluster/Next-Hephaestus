package k8s

import (
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/billing"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/store"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/tenant"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	core "k8s.io/api/core/v1"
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
	if err := db.FinishArtifactCopy(ctx, v.ID, 1, true); err != nil {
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
	research, err := db.Usage(ctx, "research", now, now.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if len(research) != 1 || research[0].TenantID != alice.ID || research[0].WorkloadName != name ||
		research[0].CPUMillis != 250 || research[0].MemoryMiB != 256 || research[0].CostMicros != 2000 {
		t.Fatalf("research usage = %+v", research)
	}
	lab, err := db.Usage(ctx, "lab", now, now.Add(time.Minute))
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
