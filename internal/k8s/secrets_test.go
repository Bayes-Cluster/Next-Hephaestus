package k8s

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	core "k8s.io/api/core/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/utils/ptr"
)

func TestVaultMetadataAndWorkloadInjection(t *testing.T) {
	ctx := t.Context()
	const ns = "u-alice"
	client := fake.NewSimpleClientset(&core.Secret{
		ObjectMeta: meta.ObjectMeta{Name: "heph-sec-system", Namespace: ns},
		Data:       map[string][]byte{"SYSTEM": []byte("system-credential")},
	})
	m := New(client, nil, &config.Config{})
	if _, err := m.Storage.SetSecret(ctx, ns, "train", map[string]string{"KEY": "vault-value", "OLD": "obsolete"}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Storage.SetSecret(ctx, ns, "train", map[string]string{"KEY": "replacement-value"}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Storage.SetSecret(ctx, ns, "system", map[string]string{"KEY": "overwrite"}); err == nil {
		t.Fatal("overwrote a system secret")
	}
	items, err := m.Storage.ListSecrets(ctx, ns)
	if err != nil || len(items) != 1 || items[0].Name != "train" || !slices.Equal(items[0].Keys, []string{"KEY"}) {
		t.Fatalf("vault metadata: %+v, %v", items, err)
	}
	raw, err := json.Marshal(items)
	if err != nil || strings.Contains(string(raw), "replacement-value") {
		t.Fatal("vault metadata exposed the secret value")
	}
	opts := api.WorkloadStorage{MountWorkspace: ptr.To(false), EnvSecrets: []string{"train"}}
	pod := core.PodSpec{Containers: []core.Container{{Name: "main"}}, InitContainers: []core.Container{{Name: "git-clone"}}}
	if err := m.Storage.applyStorage(ctx, m.Jobs.cfg.Server, "u-bob", nil, opts, api.FlavorInfo{}, false, &pod, nil); err == nil {
		t.Fatal("another tenant referenced the secret")
	}
	if err := m.Storage.applyStorage(ctx, m.Jobs.cfg.Server, ns, nil, opts, api.FlavorInfo{}, false, &pod, nil); err != nil {
		t.Fatal(err)
	}
	main, init := pod.Containers[0], pod.InitContainers[0]
	if len(main.EnvFrom) != 1 || main.EnvFrom[0].SecretRef.Name != "heph-sec-train" || len(init.EnvFrom) != 0 {
		t.Fatalf("unexpected environment sources: main = %+v, init = %+v", main.EnvFrom, init.EnvFrom)
	}
}
