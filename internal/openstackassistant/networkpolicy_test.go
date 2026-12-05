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
	"strings"
	"testing"

	assistantv1 "github.com/openstack-k8s-operators/openstack-operator/api/assistant/v1beta1"
	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func networkTestClient(t *testing.T, objects ...client.Object) client.Client {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := discoveryv1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	api := &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Name: "kubernetes", Namespace: "default"},
		Spec:       corev1.ServiceSpec{ClusterIPs: []string{"172.30.0.1"}, Ports: []corev1.ServicePort{{Port: 443}}},
	}
	apiEndpoints := &discoveryv1.EndpointSlice{
		ObjectMeta:  metav1.ObjectMeta{Name: "kubernetes", Namespace: "default", Labels: map[string]string{discoveryv1.LabelServiceName: "kubernetes"}},
		AddressType: discoveryv1.AddressTypeIPv4,
		Endpoints:   []discoveryv1.Endpoint{{Addresses: []string{"192.0.2.10"}}},
		Ports:       []discoveryv1.EndpointPort{{Port: ptr.To(int32(6443))}},
	}
	return fake.NewClientBuilder().WithScheme(scheme).WithObjects(append(objects, api, apiEndpoints)...).Build()
}

func testBackendService() *corev1.Service {
	return &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Name: "lightspeed-stack", Namespace: "openstack"},
		Spec: corev1.ServiceSpec{
			ClusterIPs: []string{"172.30.0.20"},
			Selector:   map[string]string{"app": "lightspeed"},
			Ports:      []corev1.ServicePort{{Port: 8443, TargetPort: intstr.FromInt32(8321)}},
		},
	}
}

func TestAssistantNetworkPolicyDefaults(t *testing.T) {
	instance := newTestInstance()
	instance.UID = types.UID("assistant-one")
	reader := networkTestClient(t, testBackendService())
	policy, err := AssistantNetworkPolicy(context.Background(), reader, instance, AssistantPodSpec(instance, "hash", nil))
	if err != nil {
		t.Fatal(err)
	}
	if policy.Spec.PodSelector.MatchLabels["assistant.openstack.org/uid"] != "assistant-one" {
		t.Fatal("policy must select this Assistant alone")
	}
	if len(policy.Spec.PolicyTypes) != 1 || policy.Spec.PolicyTypes[0] != networkingv1.PolicyTypeEgress || len(policy.Spec.Ingress) != 0 {
		t.Fatal("policy must restrict egress only")
	}
	foundBackend, foundAPI := false, false
	for _, rule := range policy.Spec.Egress {
		if len(rule.To) == 0 || len(rule.Ports) == 0 {
			t.Fatal("default rules must not allow every destination or every port")
		}
		for _, peer := range rule.To {
			if peer.IPBlock != nil && peer.IPBlock.CIDR == "192.0.2.10/32" && rule.Ports[0].Port.IntVal == 6443 {
				foundAPI = true
			}
			if peer.PodSelector != nil && peer.PodSelector.MatchLabels["app"] == "lightspeed" {
				foundBackend = peer.NamespaceSelector.MatchLabels["kubernetes.io/metadata.name"] == "openstack" && rule.Ports[0].Port.IntVal == 8321
			}
		}
	}
	if !foundBackend || !foundAPI {
		t.Fatal("missing backend target port or Kubernetes API connection")
	}
}

func TestEndpointEgress(t *testing.T) {
	for _, tc := range []struct {
		name, endpoint, errorContains string
		additional                    bool
	}{
		{name: "service", endpoint: "https://lightspeed-stack.openstack.svc:8443/v1"},
		{name: "cluster suffix", endpoint: "https://lightspeed-stack.openstack.svc.cluster.local.:8443/v1"},
		{name: "short service", endpoint: "https://lightspeed-stack:8443/v1"},
		{name: "external requires declaration", endpoint: "https://git.example.test", errorContains: "additionalEgress"},
		{name: "external declared", endpoint: "https://git.example.test", additional: true},
		{name: "missing service", endpoint: "http://missing.openstack.svc", errorContains: "discover Service"},
		{name: "wrong port", endpoint: "https://lightspeed-stack.openstack.svc:443", errorContains: "no matching TCP port"},
		{name: "bad port", endpoint: "https://lightspeed-stack:65536", errorContains: "between 1 and 65535"},
		{name: "userinfo", endpoint: "https://secret@example.test", errorContains: "without user information"},
		{name: "wrong scheme", endpoint: "ftp://example.test", errorContains: "HTTP(S)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := endpointEgress(context.Background(), networkTestClient(t, testBackendService()), "openstack", tc.endpoint, tc.additional)
			if tc.errorContains == "" && err != nil {
				t.Fatal(err)
			}
			if tc.errorContains != "" && (err == nil || !strings.Contains(err.Error(), tc.errorContains)) {
				t.Fatalf("expected %q, got %v", tc.errorContains, err)
			}
		})
	}
}

func TestEndpointEgressDoesNotBroadenSelectorlessService(t *testing.T) {
	service := testBackendService()
	service.Spec.Selector = nil
	reader := networkTestClient(t, service)
	_, err := endpointEgress(context.Background(), reader, "openstack", "https://lightspeed-stack:8443", false)
	if err == nil {
		t.Fatal("selectorless Service must require explicit rules")
	}
	rules, err := endpointEgress(context.Background(), reader, "openstack", "https://lightspeed-stack:8443", true)
	if err != nil || len(rules) != 0 {
		t.Fatal("explicit rules must not cause a namespace-wide automatic allow")
	}
}

func TestNetworkPolicyUsesEffectiveEnvironmentAndAdditionalModels(t *testing.T) {
	instance := newTestInstance()
	instance.Spec.Env = []corev1.EnvVar{
		{Name: "LIGHTSPEED_URL", Value: "https://192.0.2.20:8443"},
		{Name: "LIGHTSPEED_ADDITIONAL_MODELS", Value: `[{"name":"other","baseURL":"https://[2001:db8::1]:9443"}]`},
	}
	policy, err := AssistantNetworkPolicy(context.Background(), networkTestClient(t), instance,
		AssistantPodSpec(instance, "hash", map[string]string{"tools": "http://192.0.2.30:8080/mcp"}))
	if err != nil {
		t.Fatal(err)
	}
	addresses := map[string]bool{}
	for _, rule := range policy.Spec.Egress {
		for _, peer := range rule.To {
			if peer.IPBlock != nil {
				addresses[peer.IPBlock.CIDR] = true
			}
		}
	}
	for _, cidr := range []string{"192.0.2.20/32", "2001:db8::1/128", "192.0.2.30/32"} {
		if !addresses[cidr] {
			t.Errorf("missing configured endpoint %s", cidr)
		}
	}
}

func TestNetworkPolicyValueFromRequiresExplicitRules(t *testing.T) {
	instance := newTestInstance()
	instance.Spec.Env = []corev1.EnvVar{{Name: "LIGHTSPEED_URL", ValueFrom: &corev1.EnvVarSource{}}}
	pod := AssistantPodSpec(instance, "hash", nil)
	_, err := AssistantNetworkPolicy(context.Background(), networkTestClient(t), instance, pod)
	if err == nil || !strings.Contains(err.Error(), "valueFrom") {
		t.Fatalf("expected an explicit destination requirement, got %v", err)
	}
	extra := ipEgress("192.0.2.50", 443, corev1.ProtocolTCP)
	instance.Spec.NetworkPolicy = &assistantv1.AssistantNetworkPolicySpec{AdditionalEgress: []networkingv1.NetworkPolicyEgressRule{extra}}
	policy, err := AssistantNetworkPolicy(context.Background(), networkTestClient(t), instance, pod)
	if err != nil {
		t.Fatal(err)
	}
	policy.Spec.Egress[1].To[0].IPBlock.CIDR = "192.0.2.51/32"
	if instance.Spec.NetworkPolicy.AdditionalEgress[0].To[0].IPBlock.CIDR != "192.0.2.50/32" {
		t.Fatal("building a policy must not mutate the CR's additional rules")
	}
}

func TestNetworkPolicyFollowsServiceChanges(t *testing.T) {
	instance := newTestInstance()
	service := testBackendService()
	reader := networkTestClient(t, service)
	service.Spec.Selector = map[string]string{"app": "replacement"}
	if err := reader.Update(context.Background(), service); err != nil {
		t.Fatal(err)
	}
	policy, err := AssistantNetworkPolicy(context.Background(), reader, instance, AssistantPodSpec(instance, "hash", nil))
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, rule := range policy.Spec.Egress {
		for _, peer := range rule.To {
			if peer.PodSelector != nil && peer.PodSelector.MatchLabels["app"] == "replacement" {
				found = true
			}
			if peer.PodSelector != nil && peer.PodSelector.MatchLabels["app"] == "lightspeed" {
				t.Fatal("old Service selector is still allowed")
			}
		}
	}
	if !found {
		t.Fatal("updated Service selector missing")
	}
}

func TestMappedIPv4EndpointDoesNotAllowIPv6Range(t *testing.T) {
	rules, err := endpointEgress(context.Background(), networkTestClient(t), "openstack", "https://[::ffff:192.0.2.20]:8443", false)
	if err != nil {
		t.Fatal(err)
	}
	if len(rules) != 1 || rules[0].To[0].IPBlock.CIDR != "192.0.2.20/32" {
		t.Fatal("IPv4-mapped address must allow one IPv4 address, not an IPv6 /32")
	}
}

func TestNetworkPolicyFollowsAPIEndpointSliceChanges(t *testing.T) {
	reader := networkTestClient(t)
	slice := &discoveryv1.EndpointSlice{}
	key := client.ObjectKey{Namespace: "default", Name: "kubernetes"}
	if err := reader.Get(context.Background(), key, slice); err != nil {
		t.Fatal(err)
	}
	slice.Endpoints[0].Addresses = []string{"192.0.2.11"}
	if err := reader.Update(context.Background(), slice); err != nil {
		t.Fatal(err)
	}
	instance := newTestInstance()
	instance.Spec.Env = []corev1.EnvVar{{Name: "LIGHTSPEED_URL", Value: "https://192.0.2.20"}}
	policy, err := AssistantNetworkPolicy(context.Background(), reader, instance, AssistantPodSpec(instance, "hash", nil))
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, rule := range policy.Spec.Egress {
		for _, peer := range rule.To {
			if peer.IPBlock != nil && peer.IPBlock.CIDR == "192.0.2.10/32" {
				t.Fatal("old API backend remains allowed")
			}
			if peer.IPBlock != nil && peer.IPBlock.CIDR == "192.0.2.11/32" {
				found = true
			}
		}
	}
	if !found {
		t.Fatal("new API backend missing")
	}
	slice.Endpoints[0].Conditions.Ready = ptr.To(false)
	if err := reader.Update(context.Background(), slice); err != nil {
		t.Fatal(err)
	}
	if _, err := AssistantNetworkPolicy(context.Background(), reader, instance, AssistantPodSpec(instance, "hash", nil)); err == nil {
		t.Fatal("missing ready API backend must be reported")
	}
}
