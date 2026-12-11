/*
Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at
    http://www.apache.org/licenses/LICENSE-2.0
Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package openstackassistant

import (
	"context"
	"fmt"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"

	"github.com/openstack-k8s-operators/lib-common/modules/common"
	"github.com/openstack-k8s-operators/lib-common/modules/common/clusterdns"
	assistantv1 "github.com/openstack-k8s-operators/openstack-operator/api/assistant/v1beta1"
	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// AssistantPodLabels isolates policies for distinct Assistants in one namespace
// while retaining the shared label required by OpenStackClient MCP ingress.
func AssistantPodLabels(instance *assistantv1.OpenStackAssistant) map[string]string {
	return map[string]string{
		common.AppSelector:            "openstackassistant",
		"assistant.openstack.org/uid": string(instance.UID),
	}
}

// IsolatedNetworkPolicySpec denies new connections in each selected direction.
func IsolatedNetworkPolicySpec(instance *assistantv1.OpenStackAssistant) networkingv1.NetworkPolicySpec {
	spec := networkingv1.NetworkPolicySpec{
		PodSelector: metav1.LabelSelector{MatchLabels: AssistantPodLabels(instance)},
	}
	mode := instance.Spec.NetworkPolicy.EffectiveMode()
	if mode == assistantv1.NetworkPolicyIngress || mode == assistantv1.NetworkPolicyIngressEgress {
		spec.PolicyTypes = append(spec.PolicyTypes, networkingv1.PolicyTypeIngress)
	}
	if instance.Spec.NetworkPolicy.EgressEnabled() {
		spec.PolicyTypes = append(spec.PolicyTypes, networkingv1.PolicyTypeEgress)
	}
	return spec
}

// ClusterDNSDomain reads the DNS search domains that kubelet sets on the operator pod.
// If no cluster search domains are available, use the shared OpenShift default.
func ClusterDNSDomain(resolvConfPath string) string {
	domain := clusterdns.GetDNSClusterDomain()
	config, err := os.ReadFile(resolvConfPath)
	if err != nil {
		return domain
	}
	for line := range strings.SplitSeq(string(config), "\n") {
		fields := strings.Fields(strings.ToLower(line))
		if len(fields) == 0 || (fields[0] != "search" && fields[0] != "domain") {
			continue
		}
		// Only the last search/domain directive applies. In ClusterFirst pods
		// kubelet puts <namespace>.svc.<domain> and svc.<domain> first.
		domain = clusterdns.GetDNSClusterDomain()
		if fields[0] == "search" && len(fields) >= 3 {
			_, suffix, _ := strings.Cut(strings.TrimSuffix(fields[1], "."), ".")
			serviceSearch := strings.TrimSuffix(fields[2], ".")
			if candidate, ok := strings.CutPrefix(serviceSearch, "svc."); ok && candidate != "" && serviceSearch == suffix {
				domain = candidate
			}
		}
	}
	return domain
}

// AssistantNetworkPolicy builds the baseline from the primary Lightspeed URL and
// resolved OpenStackClient references. Additional tools need administrator rules.
func AssistantNetworkPolicy(ctx context.Context, reader client.Reader, instance *assistantv1.OpenStackAssistant, resolvedMCPServers map[string]string, clusterDomain string) (*networkingv1.NetworkPolicy, error) {
	policy := &networkingv1.NetworkPolicy{
		ObjectMeta: metav1.ObjectMeta{Name: instance.Name, Namespace: instance.Namespace},
		Spec:       IsolatedNetworkPolicySpec(instance),
	}
	if !instance.Spec.NetworkPolicy.EgressEnabled() {
		return policy, nil
	}
	policy.Spec.Egress = []networkingv1.NetworkPolicyEgressRule{dnsEgress()}

	// oc uses the in-cluster API Service. Include both its virtual address and
	// backend addresses because Service DNAT ordering varies between CNIs.
	apiService := &corev1.Service{}
	if err := reader.Get(ctx, types.NamespacedName{Namespace: "default", Name: "kubernetes"}, apiService); err != nil {
		return nil, fmt.Errorf("discover Kubernetes API Service: %w", err)
	}
	for _, port := range apiService.Spec.Ports {
		for _, address := range apiService.Spec.ClusterIPs {
			policy.Spec.Egress = append(policy.Spec.Egress, ipEgress(address, port.Port, corev1.ProtocolTCP))
		}
	}
	apiEndpoints := &discoveryv1.EndpointSliceList{}
	if err := reader.List(ctx, apiEndpoints, client.InNamespace("default"), client.MatchingLabels{discoveryv1.LabelServiceName: "kubernetes"}); err != nil {
		return nil, fmt.Errorf("discover Kubernetes API EndpointSlices: %w", err)
	}
	apiBackendCount := 0
	for _, slice := range apiEndpoints.Items {
		for _, endpoint := range slice.Endpoints {
			if endpoint.Conditions.Ready != nil && !*endpoint.Conditions.Ready {
				continue
			}
			for _, address := range endpoint.Addresses {
				if net.ParseIP(address) == nil {
					continue
				}
				for _, port := range slice.Ports {
					if port.Port != nil && (port.Protocol == nil || *port.Protocol == corev1.ProtocolTCP) {
						policy.Spec.Egress = append(policy.Spec.Egress, ipEgress(address, *port.Port, corev1.ProtocolTCP))
						apiBackendCount++
					}
				}
			}
		}
	}
	if apiBackendCount == 0 {
		return nil, fmt.Errorf("kubernetes API EndpointSlices have no ready TCP backend")
	}

	endpoints := []string{instance.Spec.LightspeedStack.BaseURL}
	for _, mcp := range instance.Spec.MCPServers {
		if mcp.OpenStackClientRef != "" {
			endpoints = append(endpoints, resolvedMCPServers[mcp.Name])
		}
	}
	seen := map[string]bool{}
	for _, endpoint := range endpoints {
		if seen[endpoint] {
			continue
		}
		seen[endpoint] = true
		rules, err := endpointEgress(ctx, reader, instance.Namespace, endpoint, clusterDomain)
		if err != nil {
			return nil, err
		}
		policy.Spec.Egress = append(policy.Spec.Egress, rules...)
	}
	return policy, nil
}

func dnsEgress() networkingv1.NetworkPolicyEgressRule {
	return networkingv1.NetworkPolicyEgressRule{
		To: []networkingv1.NetworkPolicyPeer{
			{
				NamespaceSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"kubernetes.io/metadata.name": "openshift-dns"}},
				PodSelector:       &metav1.LabelSelector{MatchLabels: map[string]string{"dns.operator.openshift.io/daemonset-dns": "default"}},
			},
			{
				NamespaceSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"kubernetes.io/metadata.name": "kube-system"}},
				PodSelector:       &metav1.LabelSelector{MatchLabels: map[string]string{"k8s-app": "kube-dns"}},
			},
		},
		Ports: []networkingv1.NetworkPolicyPort{
			{Protocol: ptr.To(corev1.ProtocolUDP), Port: ptr.To(intstr.FromInt32(53))},
			{Protocol: ptr.To(corev1.ProtocolTCP), Port: ptr.To(intstr.FromInt32(53))},
			{Protocol: ptr.To(corev1.ProtocolUDP), Port: ptr.To(intstr.FromInt32(5353))},
			{Protocol: ptr.To(corev1.ProtocolTCP), Port: ptr.To(intstr.FromInt32(5353))},
		},
	}
}

func endpointEgress(ctx context.Context, reader client.Reader, namespace, endpoint, clusterDomain string) ([]networkingv1.NetworkPolicyEgressRule, error) {
	u, err := url.Parse(endpoint)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil {
		return nil, fmt.Errorf("expected an HTTP(S) endpoint without user information")
	}
	port := int64(80)
	if u.Scheme == "https" {
		port = 443
	}
	if u.Port() != "" {
		port, err = strconv.ParseInt(u.Port(), 10, 32)
		if err != nil || port < 1 || port > 65535 {
			return nil, fmt.Errorf("endpoint port must be between 1 and 65535")
		}
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if net.ParseIP(host) != nil {
		return []networkingv1.NetworkPolicyEgressRule{ipEgress(host, int32(port), corev1.ProtocolTCP)}, nil
	}
	parts := strings.SplitN(host, ".", 3)
	qualified := len(parts) == 3 && parts[2] == "svc."+clusterDomain
	if !qualified && (strings.HasSuffix(u.Hostname(), ".") || (len(parts) == 3 && parts[2] != "svc")) {
		// Absolute or dotted external names need an administrator-managed policy.
		return nil, nil
	}
	serviceName := parts[0]
	if len(parts) > 1 {
		namespace = parts[1]
	}
	service := &corev1.Service{}
	if err := reader.Get(ctx, types.NamespacedName{Namespace: namespace, Name: serviceName}, service); err != nil {
		// A two-label hostname may be either <service>.<namespace> or external DNS.
		if len(parts) == 2 && apierrors.IsNotFound(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("discover Service %s/%s: %w", namespace, serviceName, err)
	}
	if service.Spec.Type == corev1.ServiceTypeExternalName || len(service.Spec.Selector) == 0 {
		return nil, nil
	}
	for _, servicePort := range service.Spec.Ports {
		if servicePort.Port != int32(port) || (servicePort.Protocol != "" && servicePort.Protocol != corev1.ProtocolTCP) {
			continue
		}
		targetPort := servicePort.TargetPort
		if targetPort == (intstr.IntOrString{}) {
			targetPort = intstr.FromInt32(servicePort.Port)
		}
		rules := []networkingv1.NetworkPolicyEgressRule{{
			To: []networkingv1.NetworkPolicyPeer{{
				NamespaceSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"kubernetes.io/metadata.name": namespace}},
				PodSelector:       &metav1.LabelSelector{MatchLabels: service.Spec.Selector},
			}},
			Ports: []networkingv1.NetworkPolicyPort{{Protocol: ptr.To(corev1.ProtocolTCP), Port: &targetPort}},
		}}
		for _, address := range service.Spec.ClusterIPs {
			if net.ParseIP(address) != nil {
				rules = append(rules, ipEgress(address, servicePort.Port, corev1.ProtocolTCP))
			}
		}
		return rules, nil
	}
	return nil, fmt.Errorf("service %s/%s has no matching TCP port", namespace, serviceName)
}

func ipEgress(address string, port int32, protocol corev1.Protocol) networkingv1.NetworkPolicyEgressRule {
	ip := net.ParseIP(address)
	bits := 128
	if ip.To4() != nil {
		bits = 32
	}
	// Canonicalize IPv4-mapped IPv6 addresses before choosing a /32 prefix.
	// Keeping the IPv6 spelling with /32 would describe a much larger network.
	address = ip.String()
	return networkingv1.NetworkPolicyEgressRule{
		To:    []networkingv1.NetworkPolicyPeer{{IPBlock: &networkingv1.IPBlock{CIDR: fmt.Sprintf("%s/%d", address, bits)}}},
		Ports: []networkingv1.NetworkPolicyPort{{Protocol: &protocol, Port: ptr.To(intstr.FromInt32(port))}},
	}
}
