package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/auth"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/k8s"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/tenant"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
	ktesting "k8s.io/client-go/testing"
)

// TestFormOptions covers the candidates the server hands to the console forms and the check
// each one gets when it is submitted.
func TestFormOptions(t *testing.T) {
	db := phase4Store(t)
	cfg, err := config.Load("../../configs/server.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Datasets = nil
	cfg.Tenant.StorageClasses = []config.StorageClass{
		{Name: "local-path", AccessModes: []string{"ReadWriteOnce"}, Default: true, Description: "Node-local"},
		{Name: "shared-rwx", AccessModes: []string{"ReadWriteMany", "ReadOnlyMany"}, AllowExpansion: true, Description: "Shared"},
	}
	cfg.Auth.AdminUsernames = []string{"admin"}
	cfg.Auth.DevStaticTokens = map[string]string{"fixture-admin": "admin", "fixture-member": "alice"}
	v, err := auth.NewStaticVerifier(cfg.Auth)
	if err != nil {
		t.Fatal(err)
	}
	clusterQueues := tenant.KueueResource(cfg.Tenant.KueueAPIVersion, "clusterqueues")
	client := fake.NewSimpleClientset()
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		clusterQueues: "ClusterQueueList",
	}, &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": cfg.Tenant.KueueAPIVersion, "kind": "ClusterQueue",
		"metadata": map[string]any{"name": cfg.Tenant.DefaultClusterQueue},
	}})
	h := New(cfg, v, tenant.New(client, dyn, cfg), k8s.New(client, dyn, cfg), nil, nil, Options{Store: db})
	bear := func(method, path, who, body string) *http.Request {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		if who != "" {
			r.Header.Set("Authorization", "Bearer fixture-"+who)
		}
		return r
	}

	// Every isolation profile the server lists is accepted for a tenant, and so is clearing
	// it. Nothing else is.
	w := checkRequest(t, h, bear("GET", "/api/v1/admin/options", "admin", ""), 200, "")
	var options api.AdminOptions
	if err := json.Unmarshal(w.Body.Bytes(), &options); err != nil {
		t.Fatal(err)
	}
	var me api.UserInfo
	if err := json.Unmarshal(checkRequest(t, h, bear("GET", "/api/v1/me", "member", ""), 200, "").Body.Bytes(), &me); err != nil || me.ID == "" {
		t.Fatalf("member identity: %v", err)
	}
	governance := "/api/v1/admin/tenants/" + me.ID
	for _, profile := range append(slices.Clone(options.IsolationProfiles), "") {
		checkRequest(t, h, bear("PATCH", governance, "admin", `{"isolation_profile":"`+profile+`"}`), 200, `"isolation_profile":"`+profile+`"`)
	}
	checkRequest(t, h, bear("PATCH", governance, "admin", `{"isolation_profile":"passthrough"}`), 400, "invalid isolation profile")

	// The same vocabulary bounds a flavor: every profile the server lists can be saved.
	const flavor = `"cpu":"4","memory":"16Gi","gpu":1,"supported_kinds":["job"]`
	for name, tc := range map[string]struct{ fields, want string }{
		"shared-slice": {`,"gpu_mem_mib":8192,"isolation_profile":"shared-vgpu"`, `"isolation_profile":"shared-vgpu"`},
		"whole-gpu":    {`,"isolation_profile":"exclusive-gpu","node_selector":{"nvidia.com/gpu.pool":"exclusive"}`, `"isolation_profile":"exclusive-gpu"`},
		"mig-slice":    {`,"isolation_profile":"mig","mig_resource":"nvidia.com/mig-1g.5gb","node_selector":{"nvidia.com/mig.policy":"mixed"}`, `"isolation_profile":"mig"`},
		"passthrough":  {`,"isolation_profile":"passthrough"`, "invalid isolation profile in flavor"},
	} {
		status := http.StatusCreated
		if name == "passthrough" {
			status = http.StatusBadRequest
		}
		checkRequest(t, h, bear("POST", "/api/v1/admin/flavors", "admin", `{"name":"`+name+`",`+flavor+tc.fields+`}`), status, tc.want)
	}

	// Storage classes are listed for every tenant, because volumes belong to tenants.
	checkRequest(t, h, bear("GET", "/api/v1/storage-classes", "", ""), 401, "UNAUTHENTICATED")
	w = checkRequest(t, h, bear("GET", "/api/v1/storage-classes", "member", ""), 200, "")
	var classes []config.StorageClass
	if err := json.Unmarshal(w.Body.Bytes(), &classes); err != nil || !reflect.DeepEqual(classes, cfg.Tenant.StorageClasses) {
		t.Fatalf("storage classes = %s, %v", w.Body, err)
	}

	// Rates stay integer micros. A fractional, negative or overflowing amount is refused
	// before it reaches a rate card version.
	for _, body := range []string{
		`{"currency":"USD","gpu_hour_micros":2.5}`, `{"currency":"USD","gpu_hour_micros":2500000.0}`,
		`{"currency":"USD","gpu_hour_micros":1e6}`, `{"currency":"USD","gpu_hour_micros":"2500000"}`,
		`{"currency":"USD","gpu_hour_micros":-1}`, `{"currency":"USD","gpu_hour_micros":9223372036854775808}`,
	} {
		checkRequest(t, h, bear("PUT", "/api/v1/admin/billing/rates", "admin", body), 400, "INVALID_ARGUMENT")
	}
	checkRequest(t, h, bear("PUT", "/api/v1/admin/billing/rates", "admin", `{"currency":"USD","gpu_hour_micros":2500000}`), 200, `"gpu_hour_micros":2500000`)
	checkRequest(t, h, bear("PUT", "/api/v1/admin/flavors/mig-slice", "admin", `{"cpu":"4","memory":"16Gi","gpu":1,"supported_kinds":["job"],`+
		`"isolation_profile":"mig","mig_resource":"nvidia.com/mig-1g.5gb","node_selector":{"nvidia.com/mig.policy":"mixed"},"hourly_rate_micros":0.6}`), 400, "INVALID_ARGUMENT")

	// A rate holds at most MaxRateMicros, the largest integer a browser keeps exact. Above it
	// nothing is saved, for a rate card or for a flavor, so the console never rounds a rate.
	checkRequest(t, h, bear("PUT", "/api/v1/admin/billing/rates", "admin", `{"currency":"USD","gpu_hour_micros":9007199254740991}`), 200, `"gpu_hour_micros":9007199254740991`)
	checkRequest(t, h, bear("PUT", "/api/v1/admin/billing/rates", "admin", `{"currency":"USD","gpu_hour_micros":9007199254740992}`), 400,
		"rates must be between 0 and 9007199254740991 micros")
	const slice = flavor + `,"gpu_mem_mib":8192,"isolation_profile":"shared-vgpu"`
	checkRequest(t, h, bear("PUT", "/api/v1/admin/flavors/shared-slice", "admin", `{`+slice+`,"hourly_rate_micros":9007199254740991}`), 200, `"hourly_rate_micros":9007199254740991`)
	checkRequest(t, h, bear("PUT", "/api/v1/admin/flavors/shared-slice", "admin", `{`+slice+`,"hourly_rate_micros":9007199254740992}`), 400, "INVALID_ARGUMENT")
	// The rate that was saved last is kept, not the refused one.
	checkRequest(t, h, bear("GET", "/api/v1/admin/flavors", "admin", ""), 200, `"hourly_rate_micros":9007199254740991,"name":"shared-slice"`)
}

// TestQueueBindingFollowsTheCluster covers a binding that outlives the queue it names: the
// saved value is still listed, yet saving it again is refused like any other unknown queue.
func TestQueueBindingFollowsTheCluster(t *testing.T) {
	db := phase4Store(t)
	cfg := &config.Config{Tenant: config.Tenant{DefaultClusterQueue: "default-cq", KueueAPIVersion: "kueue.x-k8s.io/v1beta1"},
		Auth: config.Auth{AdminUsernames: []string{"admin"}, DevStaticTokens: map[string]string{"fixture-admin": "admin"}}}
	v, err := auth.NewStaticVerifier(cfg.Auth)
	if err != nil {
		t.Fatal(err)
	}
	clusterQueues := tenant.KueueResource(cfg.Tenant.KueueAPIVersion, "clusterqueues")
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		clusterQueues: "ClusterQueueList",
	}, &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": cfg.Tenant.KueueAPIVersion, "kind": "ClusterQueue",
		"metadata": map[string]any{"name": "default-cq"}, "spec": map[string]any{"cohortName": "cpu-pool"},
	}})
	h := New(cfg, v, nil, k8s.New(fake.NewSimpleClientset(), dyn, cfg), nil, nil, Options{Store: db})
	bear := func(method, path, body string) *http.Request {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer fixture-admin")
		return r
	}
	ctx := t.Context()
	if _, err := db.CreateGroup(ctx, api.CreateGroupRequest{DisplayName: "lab"}, "admin"); err != nil {
		t.Fatal(err)
	}
	const lab = "/api/v1/admin/groups/lab"
	// An unbound group follows the default queue. A cohort is still checked against it.
	checkRequest(t, h, bear("PATCH", lab, `{"cluster_queue":""}`), 204, "")
	checkRequest(t, h, bear("PATCH", lab, `{"cohort":"other-pool"}`), 400, `ClusterQueue \"default-cq\" is not in cohort \"other-pool\"`)
	checkRequest(t, h, bear("PATCH", lab, `{"cluster_queue":"default-cq","cohort":"cpu-pool"}`), 204, "")
	if err := dyn.Resource(clusterQueues).Delete(ctx, "default-cq", meta.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	checkRequest(t, h, bear("GET", "/api/v1/admin/groups", ""), 200, `"cluster_queue":"default-cq","cohort":"cpu-pool"`)
	checkRequest(t, h, bear("GET", "/api/v1/admin/options", ""), 200, `"cluster_queues":[]`)
	checkRequest(t, h, bear("PATCH", lab, `{"cluster_queue":"default-cq"}`), 400, `ClusterQueue \"default-cq\" is not in the cluster`)
	// Returning to the default queue still works, because that is what the group follows.
	checkRequest(t, h, bear("PATCH", lab, `{"cluster_queue":"","cohort":""}`), 204, "")

	// While the cluster cannot be read, a binding is neither saved nor reported as unknown.
	// The rest of the group stays editable.
	dyn.PrependReactor("list", "clusterqueues", func(ktesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("kueue is down")
	})
	checkRequest(t, h, bear("GET", "/api/v1/admin/options", ""), 503, "ClusterQueues are unavailable: kueue is down")
	checkRequest(t, h, bear("PATCH", lab, `{"cluster_queue":"default-cq"}`), 503, "ClusterQueues are unavailable: kueue is down")
	checkRequest(t, h, bear("PATCH", lab, `{"display_name":"Renamed"}`), 204, "")
}
