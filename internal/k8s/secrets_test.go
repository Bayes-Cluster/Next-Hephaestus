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
	// A patch changes the keys it names and drops the ticked one, leaving the rest as they are.
	// Removing a key that is already gone is a no-op, not an error.
	if _, err := m.Storage.SetSecret(ctx, ns, "train", map[string]string{"KEY": "v", "OLD": "o"}); err != nil {
		t.Fatal(err)
	}
	info, err := m.Storage.PatchSecret(ctx, ns, "train", map[string]string{"EXTRA": "added"}, []string{"OLD"})
	if err != nil || !slices.Equal(info.Keys, []string{"EXTRA", "KEY"}) {
		t.Fatalf("patch = %+v, %v", info, err)
	}
	if _, err := m.Storage.PatchSecret(ctx, ns, "train", nil, []string{"EXTRA", "KEY"}); err == nil {
		t.Fatal("a patch emptied the secret")
	}
	if _, err := m.Storage.PatchSecret(ctx, ns, "system", map[string]string{"KEY": "x"}, nil); err == nil {
		t.Fatal("patched a system secret")
	}
	if _, err := m.Storage.SetSecret(ctx, ns, "train", map[string]string{"KEY": "replacement-value"}); err != nil {
		t.Fatal(err)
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
	if err := m.Storage.applyStorage(ctx, m.Jobs.cfg.Server, "u-bob", opts, api.FlavorInfo{}, false, &pod, nil); err == nil {
		t.Fatal("another tenant referenced the secret")
	}
	if err := m.Storage.applyStorage(ctx, m.Jobs.cfg.Server, ns, opts, api.FlavorInfo{}, false, &pod, nil); err != nil {
		t.Fatal(err)
	}
	main, init := pod.Containers[0], pod.InitContainers[0]
	if len(main.EnvFrom) != 1 || main.EnvFrom[0].SecretRef.Name != "heph-sec-train" || len(init.EnvFrom) != 0 {
		t.Fatalf("unexpected environment sources: main = %+v, init = %+v", main.EnvFrom, init.EnvFrom)
	}
}
