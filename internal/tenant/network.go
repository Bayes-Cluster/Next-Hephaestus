package tenant

import (
	"context"
	"net/netip"
	"reflect"
	"slices"

	core "k8s.io/api/core/v1"
	netv1 "k8s.io/api/networking/v1"
	apie "k8s.io/apimachinery/pkg/api/errors"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/util/retry"
	"k8s.io/utils/ptr"
)

const isolationPolicy = "next-hephaestus-tenant-isolation"

func (r *Reconciler) ensureNetworkPolicy(ctx context.Context, ns string) error {
	cfg := r.cfg.Tenant.NetworkPolicy
	if !cfg.Enabled {
		return nil
	}
	intra := netv1.NetworkPolicyPeer{PodSelector: &meta.LabelSelector{}}
	port := func(protocol core.Protocol, number int32) netv1.NetworkPolicyPort {
		return netv1.NetworkPolicyPort{Protocol: &protocol, Port: ptr.To(intstr.FromInt32(number))}
	}
	want := &netv1.NetworkPolicy{ObjectMeta: meta.ObjectMeta{Name: isolationPolicy, Namespace: ns},
		Spec: netv1.NetworkPolicySpec{PolicyTypes: []netv1.PolicyType{netv1.PolicyTypeIngress, netv1.PolicyTypeEgress},
			Ingress: []netv1.NetworkPolicyIngressRule{{From: []netv1.NetworkPolicyPeer{intra}}},
			Egress: []netv1.NetworkPolicyEgressRule{
				{To: []netv1.NetworkPolicyPeer{intra}},
				{To: []netv1.NetworkPolicyPeer{{NamespaceSelector: &meta.LabelSelector{
					MatchLabels: map[string]string{"kubernetes.io/metadata.name": "kube-system"}},
					PodSelector: &meta.LabelSelector{MatchLabels: map[string]string{"k8s-app": "kube-dns"}}}},
					Ports: []netv1.NetworkPolicyPort{port(core.ProtocolUDP, 53), port(core.ProtocolTCP, 53)}},
			}}}
	allowService := func(namespace string, labels map[string]string, servicePort int32) {
		if namespace == "" || len(labels) == 0 || servicePort <= 0 {
			return
		}
		want.Spec.Egress = append(want.Spec.Egress, netv1.NetworkPolicyEgressRule{
			To: []netv1.NetworkPolicyPeer{{
				NamespaceSelector: &meta.LabelSelector{MatchLabels: map[string]string{"kubernetes.io/metadata.name": namespace}},
				PodSelector:       &meta.LabelSelector{MatchLabels: labels},
			}},
			Ports: []netv1.NetworkPolicyPort{port(core.ProtocolTCP, servicePort)},
		})
	}
	if s3 := r.cfg.ObjectStorage; s3.Enabled {
		allowService(s3.ServiceNamespace, s3.ServicePodLabels, s3.ServicePort)
	}
	git := r.cfg.Git
	allowService(git.ServiceNamespace, git.ServicePodLabels, git.ServicePort)
	blocked := append(slices.Clone(cfg.ClusterCIDRs), "169.254.0.0/16", "fe80::/10", "fd00:ec2::254/128")
	publicExclusions := append(slices.Clone(blocked), "0.0.0.0/8", "10.0.0.0/8", "100.64.0.0/10", "127.0.0.0/8",
		"172.16.0.0/12", "192.168.0.0/16", "224.0.0.0/3")
	if peers := cidrPeers([]string{"0.0.0.0/0", "2000::/3"}, publicExclusions); len(peers) > 0 {
		want.Spec.Egress = append(want.Spec.Egress, netv1.NetworkPolicyEgressRule{To: peers, Ports: []netv1.NetworkPolicyPort{port(core.ProtocolTCP, 443)}})
	}
	allowed := slices.Clone(cfg.AllowedEgressCIDRs)
	for _, host := range r.db.EffectiveSettings(ctx, r.cfg).Git.AllowedHosts {
		if ip, err := netip.ParseAddr(host); err == nil {
			ip = ip.Unmap()
			allowed = append(allowed, netip.PrefixFrom(ip, ip.BitLen()).String())
		}
	}
	if peers := cidrPeers(allowed, blocked); len(peers) > 0 {
		want.Spec.Egress = append(want.Spec.Egress, netv1.NetworkPolicyEgressRule{To: peers,
			Ports: []netv1.NetworkPolicyPort{port(core.ProtocolTCP, 80), port(core.ProtocolTCP, 443)}})
	}
	if peers := cidrPeers(cfg.APIServerCIDRs, []string{"169.254.0.0/16", "fe80::/10", "fd00:ec2::254/128"}); len(peers) > 0 {
		want.Spec.Egress = append(want.Spec.Egress, netv1.NetworkPolicyEgressRule{To: peers, Ports: []netv1.NetworkPolicyPort{port(core.ProtocolTCP, cfg.APIServerPort)}})
	}
	client := r.client.NetworkingV1().NetworkPolicies(ns)
	return retry.OnError(retry.DefaultRetry, func(err error) bool { return apie.IsConflict(err) || apie.IsAlreadyExists(err) }, func() error {
		current, err := client.Get(ctx, isolationPolicy, meta.GetOptions{})
		if apie.IsNotFound(err) {
			_, err = client.Create(ctx, want, meta.CreateOptions{})
			return err
		}
		if err != nil || reflect.DeepEqual(current.Spec, want.Spec) {
			return err
		}
		current.Spec = want.Spec
		_, err = client.Update(ctx, current, meta.UpdateOptions{})
		return err
	})
}

func cidrPeers(cidrs, exclusions []string) []netv1.NetworkPolicyPeer {
	var peers []netv1.NetworkPolicyPeer
	for _, cidr := range cidrs {
		base := netip.MustParsePrefix(cidr)
		block := &netv1.IPBlock{CIDR: cidr}
		covered := false
		for _, exclusion := range exclusions {
			deny := netip.MustParsePrefix(exclusion)
			if deny.Bits() <= base.Bits() && deny.Contains(base.Addr()) {
				covered = true
				break
			}
			if base.Contains(deny.Addr()) {
				block.Except = append(block.Except, exclusion)
			}
		}
		if !covered {
			slices.Sort(block.Except)
			block.Except = slices.Compact(block.Except)
			peers = append(peers, netv1.NetworkPolicyPeer{IPBlock: block})
		}
	}
	return peers
}
