package tenant

import (
	"context"
	"net/netip"
	"slices"
	"testing"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	netv1 "k8s.io/api/networking/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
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
	if got, err := r.EnsureTenant(ctx, "alice", nil); err != nil || got != ns {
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
	if _, err := r.EnsureTenant(ctx, "alice", nil); err != nil {
		t.Fatal(err)
	}
	for _, a := range clients.Actions() {
		if a.Matches("update", "networkpolicies") {
			t.Fatal("identical NetworkPolicy was rewritten")
		}
	}
}

func TestOIDCGroupsSelectDedicatedQueueAndCohort(t *testing.T) {
	cfg, err := config.Load("../../configs/server.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Datasets = nil
	cfg.Tenant.GroupClusterQueues = map[string]string{"research": "research-cq", "z-team": "other-cq"}
	cfg.Tenant.GroupCohorts = map[string]string{"research": "research-pool"}
	cq := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": cfg.Tenant.KueueAPIVersion, "kind": "ClusterQueue",
		"metadata": map[string]any{"name": "research-cq"}, "spec": map[string]any{"cohort": "research-pool"},
	}}
	ctx := context.Background()
	dyn := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), cq)
	r := New(fake.NewSimpleClientset(), dyn, cfg)
	for _, tc := range []struct {
		user    string
		groups  []string
		cluster string
	}{
		{"alice", []string{"z-team", "research"}, "research-cq"}, {"bob", []string{"unknown"}, cfg.Tenant.DefaultClusterQueue},
	} {
		ns, err := r.EnsureTenant(ctx, tc.user, tc.groups)
		if err != nil {
			t.Fatal(err)
		}
		lq, err := dyn.Resource(KueueResource(cfg.Tenant.KueueAPIVersion, "localqueues")).Namespace(ns).
			Get(ctx, cfg.Tenant.DefaultLocalQueue, meta.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		target, _, _ := unstructured.NestedString(lq.Object, "spec", "clusterQueue")
		if target != tc.cluster {
			t.Errorf("queue for %s = %q, want %q", tc.user, target, tc.cluster)
		}
	}
	cfg.Tenant.GroupCohorts["research"] = "wrong-pool"
	if _, err := r.EnsureTenant(ctx, "alice", []string{"research"}); err == nil {
		t.Fatal("accepted ClusterQueue outside its configured cohort")
	}
}
