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
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"

	"github.com/openstack-k8s-operators/lib-common/modules/common"
	assistantv1 "github.com/openstack-k8s-operators/openstack-operator/api/assistant/v1beta1"
	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	networkingv1 "k8s.io/api/networking/v1"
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

// AssistantNetworkPolicy permits only declared connections. Service selectors
// follow backend pod replacements without resolving DNS to a transient address.
// Env overrides are read from the effective pod spec, just as the image sees them.
func AssistantNetworkPolicy(ctx context.Context, reader client.Reader, instance *assistantv1.OpenStackAssistant, podSpec corev1.PodSpec) (*networkingv1.NetworkPolicy, error) {
	policy := &networkingv1.NetworkPolicy{
		ObjectMeta: metav1.ObjectMeta{Name: instance.Name, Namespace: instance.Namespace},
		Spec: networkingv1.NetworkPolicySpec{
			PodSelector: metav1.LabelSelector{MatchLabels: AssistantPodLabels(instance)},
			PolicyTypes: []networkingv1.PolicyType{networkingv1.PolicyTypeEgress},
			Egress:      []networkingv1.NetworkPolicyEgressRule{dnsEgress()},
		},
	}
	if instance.Spec.NetworkPolicy != nil {
		for _, rule := range instance.Spec.NetworkPolicy.AdditionalEgress {
			policy.Spec.Egress = append(policy.Spec.Egress, *rule.DeepCopy())
		}
	}
	hasAdditionalEgress := instance.Spec.NetworkPolicy != nil && len(instance.Spec.NetworkPolicy.AdditionalEgress) > 0
	appendEndpoint := func(endpoint string) error {
		rules, err := endpointEgress(ctx, reader, instance.Namespace, endpoint, hasAdditionalEgress)
		if err == nil {
			policy.Spec.Egress = append(policy.Spec.Egress, rules...)
		}
		return err
	}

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

	if len(podSpec.Containers) == 0 {
		return nil, fmt.Errorf("assistant pod has no container")
	}
	seen := map[string]bool{}
	for _, env := range podSpec.Containers[0].Env {
		if env.Name != "LIGHTSPEED_URL" && env.Name != "LIGHTSPEED_ADDITIONAL_MODELS" && !strings.HasPrefix(env.Name, "MCP_SERVER_") {
			continue
		}
		if env.ValueFrom != nil {
			if !hasAdditionalEgress {
				return nil, fmt.Errorf("%s uses valueFrom; configure spec.networkPolicy.additionalEgress for its destinations", env.Name)
			}
			continue
		}
		endpoints := []string{env.Value}
		if env.Name == "LIGHTSPEED_ADDITIONAL_MODELS" {
			var models []assistantv1.ModelRef
			if err := json.Unmarshal([]byte(env.Value), &models); err != nil {
				return nil, fmt.Errorf("invalid LIGHTSPEED_ADDITIONAL_MODELS JSON")
			}
			endpoints = nil
			for _, model := range models {
				if model.BaseURL != "" {
					endpoints = append(endpoints, model.BaseURL)
				}
			}
		}
		for _, endpoint := range endpoints {
			if seen[endpoint] {
				continue
			}
			seen[endpoint] = true
			if err := appendEndpoint(endpoint); err != nil {
				return nil, fmt.Errorf("%s egress: %w", env.Name, err)
			}
		}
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

func endpointEgress(ctx context.Context, reader client.Reader, namespace, endpoint string, hasAdditionalEgress bool) ([]networkingv1.NetworkPolicyEgressRule, error) {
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
	parts := strings.Split(host, ".")
	serviceName := parts[0]
	if len(parts) >= 3 && parts[2] == "svc" {
		namespace = parts[1]
	} else if len(parts) != 1 {
		if hasAdditionalEgress {
			return nil, nil
		}
		return nil, fmt.Errorf("external endpoints require spec.networkPolicy.additionalEgress")
	}
	service := &corev1.Service{}
	if err := reader.Get(ctx, types.NamespacedName{Namespace: namespace, Name: serviceName}, service); err != nil {
		return nil, fmt.Errorf("discover Service %s/%s: %w", namespace, serviceName, err)
	}
	if len(service.Spec.Selector) == 0 {
		if hasAdditionalEgress {
			return nil, nil
		}
		return nil, fmt.Errorf("service %s/%s has no pod selector; configure spec.networkPolicy.additionalEgress", namespace, serviceName)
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
