package tenant

import (
	"context"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	netv1 "k8s.io/api/networking/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
)

func TestNetworkPolicyReconcilesEgressExclusions(t *testing.T) {
	cfg, err := config.Load("../../configs/server.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Datasets = nil
	cfg.Tenant.NetworkPolicy = config.NetworkPolicy{Enabled: true, APIServerPort: 443,
		AllowedEgressCIDRs: []string{"10.0.0.0/8", "169.254.169.254/32"}, ClusterCIDRs: []string{"10.10.0.0/16"}}
	cfg.ObjectStorage = config.ObjectStorage{Enabled: true, ServiceNamespace: "hephaestus-system",
		ServicePodLabels: map[string]string{"app.kubernetes.io/name": "rustfs"}, ServicePort: 9000}
	cfg.Git.ServiceNamespace = "hephaestus-system"
	cfg.Git.ServicePodLabels = map[string]string{"app.kubernetes.io/name": "gitea"}
	cfg.Git.ServicePort = 3000
	ns := "u-alice"
	clients := fake.NewSimpleClientset(&netv1.NetworkPolicy{ObjectMeta: meta.ObjectMeta{Name: isolationPolicy, Namespace: ns}})
	r := New(clients, dynamicfake.NewSimpleDynamicClient(runtime.NewScheme()), cfg)
	ctx := context.Background()
	if got, err := r.EnsureTenant(ctx, "alice", nil, r.EnsureGroupQueue); err != nil || got != ns {
		t.Fatalf("EnsureTenant = %q, %v", got, err)
	}
	curr, err := clients.NetworkingV1().NetworkPolicies(ns).Get(ctx, isolationPolicy, meta.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	ingress := curr.Spec.Ingress
	if len(ingress) != 1 || len(ingress[0].From) != 1 || ingress[0].From[0].NamespaceSelector != nil || ingress[0].From[0].PodSelector == nil {
		t.Fatalf("ingress does not restrict peers to the tenant: %+v", ingress)
	}
	servicePorts := map[string]int32{"rustfs": 9000, "gitea": 3000}
	serviceRules := map[string]int{}
	for _, rule := range curr.Spec.Egress {
		for _, peer := range rule.To {
			if peer.NamespaceSelector == nil || peer.NamespaceSelector.MatchLabels["kubernetes.io/metadata.name"] != "hephaestus-system" {
				continue
			}
			if peer.PodSelector == nil || len(peer.PodSelector.MatchLabels) != 1 || len(rule.To) != 1 || len(rule.Ports) != 1 {
				t.Fatalf("service egress is too broad: %+v", rule)
			}
			service := peer.PodSelector.MatchLabels["app.kubernetes.io/name"]
			want := servicePorts[service]
			if want == 0 || rule.Ports[0].Port.IntVal != want || string(*rule.Ports[0].Protocol) != "TCP" {
				t.Fatalf("invalid %s service egress: %+v", service, rule)
			}
			serviceRules[service]++
		}
	}
	for service := range servicePorts {
		if serviceRules[service] != 1 {
			t.Errorf("expected one %s egress rule, got %d", service, serviceRules[service])
		}
	}
	for _, tc := range []struct {
		ip    string
		allow bool
	}{
		{"169.254.169.254", false}, {"fd00:ec2::254", false}, {"10.10.0.45", false},
		{"10.11.2.3", true}, {"192.0.2.44", true},
	} {
		ip := netip.MustParseAddr(tc.ip)
		allowed := false
		for _, rule := range curr.Spec.Egress {
			for _, peer := range rule.To {
				b := peer.IPBlock
				if b != nil && netip.MustParsePrefix(b.CIDR).Contains(ip) &&
					!slices.ContainsFunc(b.Except, func(cidr string) bool { return netip.MustParsePrefix(cidr).Contains(ip) }) {
					allowed = true
				}
			}
		}
		if allowed != tc.allow {
			t.Errorf("egress IP %s allowed = %v, want %v", ip, allowed, tc.allow)
		}
	}
	clients.ClearActions()
	if _, err := r.EnsureTenant(ctx, "alice", nil, r.EnsureGroupQueue); err != nil {
		t.Fatal(err)
	}
	for _, a := range clients.Actions() {
		if a.Matches("update", "networkpolicies") {
			t.Fatal("identical NetworkPolicy was rewritten")
		}
	}
}

func TestGroupQueuesFollowTheirBindingAndCohort(t *testing.T) {
	cfg, err := config.Load("../../configs/server.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Datasets = nil
	research := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": cfg.Tenant.KueueAPIVersion, "kind": "ClusterQueue",
		"metadata": map[string]any{"name": "research-cq"}, "spec": map[string]any{"cohortName": "research-pool"},
	}}
	ctx := context.Background()
	localQueues := KueueResource(cfg.Tenant.KueueAPIVersion, "localqueues")
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		localQueues: "LocalQueueList",
	}, research)
	queues := dyn.Resource(localQueues)
	r := New(fake.NewSimpleClientset(), dyn, cfg)
	target := func(ns, name string) string {
		t.Helper()
		queue, err := queues.Namespace(ns).Get(ctx, name, meta.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		cluster, _, _ := unstructured.NestedString(queue.Object, "spec", "clusterQueue")
		return cluster
	}
	// A bound group routes to its ClusterQueue and an unbound one to the platform default.
	alice := []api.Group{{ID: "research", ClusterQueue: "research-cq", Cohort: "research-pool"}, {ID: "playground"}}
	for range 2 {
		if _, err := r.EnsureTenant(ctx, "alice", alice, r.EnsureGroupQueue); err != nil {
			t.Fatal(err)
		}
	}
	for name, want := range map[string]string{"lq-research": "research-cq", "lq-playground": cfg.Tenant.DefaultClusterQueue} {
		if got := target("u-alice", name); got != want {
			t.Errorf("%s targets %q, want %q", name, got, want)
		}
	}
	// A tenant outside every group gets no queue.
	if _, err := r.EnsureTenant(ctx, "bob", nil, r.EnsureGroupQueue); err != nil {
		t.Fatal(err)
	}
	if list, err := queues.Namespace("u-bob").List(ctx, meta.ListOptions{}); err != nil || len(list.Items) != 0 {
		t.Fatalf("queues of a tenant without groups = %d, %v", len(list.Items), err)
	}
	// A ClusterQueue outside the group's cohort fails closed, and rebinding replaces the queue.
	for _, cohort := range []string{"other-pool", "research-pool"} {
		alice[0].Cohort = cohort
		err := r.EnsureGroupQueue(ctx, "u-alice", alice[0])
		if (err == nil) != (cohort == "research-pool") {
			t.Fatalf("cohort %q: %v", cohort, err)
		}
	}
	// An unbound group falls back to the platform default queue.
	alice[0].ClusterQueue, alice[0].Cohort = "", ""
	if _, err := r.EnsureTenant(ctx, "alice", alice, r.EnsureGroupQueue); err != nil {
		t.Fatal(err)
	}
	if got := target("u-alice", "lq-research"); got != cfg.Tenant.DefaultClusterQueue {
		t.Fatalf("rebound queue targets %q", got)
	}
	// A queue that is still terminating is neither used nor replaced until it is gone.
	expiring := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": cfg.Tenant.KueueAPIVersion, "kind": "LocalQueue",
		"metadata": map[string]any{"name": "lq-research", "namespace": "u-carol", "deletionTimestamp": time.Now().UTC().Format(time.RFC3339)},
		"spec":     map[string]any{"clusterQueue": "stale-cq"},
	}}
	if err := dyn.Tracker().Add(expiring); err != nil {
		t.Fatal(err)
	}
	if err := r.EnsureGroupQueue(ctx, "u-carol", api.Group{ID: "research"}); err == nil || !strings.Contains(err.Error(), "is being deleted") {
		t.Fatalf("accepted a terminating queue: %v", err)
	}
	if got := target("u-carol", "lq-research"); got != "stale-cq" {
		t.Fatalf("terminating queue was replaced and now targets %q", got)
	}
}
