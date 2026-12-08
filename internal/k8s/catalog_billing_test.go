package k8s

import (
	"strconv"
	"testing"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/billing"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/store"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	core "k8s.io/api/core/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/utils/ptr"
)

func TestCatalogAdmissionAndResizePinBillingRates(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(ctx, "sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	u, err := db.UpsertIdentity(ctx, api.UserInfo{Issuer: "issuer", Subject: "alice", Username: "alice"}, true, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	f := api.FlavorInfo{Name: "small", CPU: "1", Memory: "1Gi", HourlyRateMicros: ptr.To(int64(600)), SupportedKinds: []string{api.KindDevPod}}
	cfg := &config.Config{Flavors: []api.FlavorInfo{f}, Images: []config.Image{{Name: "studio", Image: "alpine:3"}}}
	if err := db.SeedCatalog(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	// Usage is billed to the group named on the Pod, whoever created the workload.
	if _, err := db.CreateGroup(ctx, api.CreateGroupRequest{DisplayName: "lab"}, "admin"); err != nil {
		t.Fatal(err)
	}
	if err := db.SetGroupMember(ctx, api.UserInfo{Role: "admin"}, "lab", u.ID, "member"); err != nil {
		t.Fatal(err)
	}
	client := fake.NewSimpleClientset()
	m := New(client, nil, cfg)
	m.Jobs.dataStore = db
	create := func(name string) {
		t.Helper()
		if _, err := m.DevPods.CreateDevPod(groupContext(ctx), u.Namespace, api.CreateDevPodRequest{Name: name, Flavor: f.Name, Image: "studio"}, ""); err != nil {
			t.Fatal(err)
		}
	}
	run := func(name string, version int, image string) {
		t.Helper()
		d, err := client.AppsV1().Deployments(u.Namespace).Get(ctx, name, meta.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		template := d.Spec.Template
		if template.Annotations[api.RateVersionAnnotation] != strconv.Itoa(version) || template.Spec.Containers[0].Image != image {
			t.Fatalf("%s template annotations = %v, image = %s", name, template.Annotations, template.Spec.Containers[0].Image)
		}
		pod := &core.Pod{ObjectMeta: template.ObjectMeta, Spec: template.Spec, Status: core.PodStatus{Phase: core.PodRunning}}
		pod.Name = name
		pod.UID = types.UID(name)
		if _, err := client.CoreV1().Pods(u.Namespace).Create(ctx, pod, meta.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	create("existing")
	create("resized")
	run("existing", 1, "alpine:3")
	f.CPU, f.HourlyRateMicros = "2", ptr.To(int64(1200))
	if err := db.MutateFlavor(ctx, f, "update", "admin", api.RateCard{}); err != nil {
		t.Fatal(err)
	}
	if err := db.MutateImage(ctx, config.Image{Name: "studio", Image: "alpine:edge"}, "update", "admin"); err != nil {
		t.Fatal(err)
	}
	create("new")
	run("new", 2, "alpine:edge")
	if _, err := m.DevPods.UpdateDevPod(ctx, u.Namespace, "resized", api.UpdateDevPodRequest{Flavor: f.Name}); err != nil {
		t.Fatal(err)
	}
	run("resized", 2, "alpine:3")

	now := time.Now().UTC().Truncate(time.Minute)
	if err := (billing.Engine{Store: db, Source: m.Observer, Config: cfg}).Tick(ctx, now); err != nil {
		t.Fatal(err)
	}
	usage, err := db.Usage(ctx, "lab", "", now, now.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	costs := map[string]int64{}
	for _, b := range usage {
		costs[b.WorkloadName] = b.CostMicros
	}
	if len(costs) != 3 || costs["existing"] != 10 || costs["new"] != 20 || costs["resized"] != 20 {
		t.Fatalf("cost per minute = %v", costs)
	}
	for _, b := range usage {
		if b.TenantID != u.ID || b.GroupID != "lab" {
			t.Fatalf("bucket %+v is not attributed to its tenant and group", b)
		}
	}
}
